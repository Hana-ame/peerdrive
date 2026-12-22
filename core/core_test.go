package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestValidHash(t *testing.T) {
	good := Hash(strings.Repeat("a", 64))
	if !ValidHash(good) {
		t.Fatal("ValidHash(64 x 'a') = false, want true")
	}
	bad := []Hash{
		"",
		"abc",
		Hash(strings.Repeat("a", 63)),
		Hash(strings.Repeat("a", 65)),
		Hash(strings.Repeat("A", 64)),
		Hash(strings.Repeat("g", 64)),
	}
	for _, h := range bad {
		if ValidHash(h) {
			t.Errorf("ValidHash(%q) = true, want false", string(h))
		}
	}
}

func TestWriteReadMsgRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	in := Request{
		V:  ProtocolVersion,
		M:  "blob.open",
		ID: 7,
		P:  json.RawMessage(`{"sha":"` + strings.Repeat("a", 64) + `","off":5}`),
	}
	if err := WriteMsg(&buf, in); err != nil {
		t.Fatalf("WriteMsg: %v", err)
	}
	raw := buf.Bytes()
	if len(raw) < 5 {
		t.Fatalf("frame too short: %d bytes", len(raw))
	}
	wantLen := len(raw) - 4
	gotLen := int(raw[0])<<24 | int(raw[1])<<16 | int(raw[2])<<8 | int(raw[3])
	if gotLen != wantLen {
		t.Fatalf("length prefix = %d, want %d", gotLen, wantLen)
	}
	var out Request
	if err := ReadMsg(&buf, &out); err != nil {
		t.Fatalf("ReadMsg: %v", err)
	}
	if out.V != in.V || out.M != in.M || out.ID != in.ID || string(out.P) != string(in.P) {
		t.Fatalf("round trip mismatch: got %+v, want %+v", out, in)
	}
	if buf.Len() != 0 {
		t.Fatalf("trailing bytes after one frame: %d", buf.Len())
	}
}

func TestReadMsgErrors(t *testing.T) {
	cases := []struct {
		name  string
		frame []byte
		want  error
		code  ErrCode
	}{
		{name: "empty frame", frame: []byte{0, 0, 0, 0}, code: ErrBadRequest},
		{name: "oversize frame", frame: []byte{0x7f, 0xff, 0xff, 0xff}, code: ErrBadRequest},
		{name: "truncated payload", frame: []byte{0, 0, 0, 5, '{', '"', 'a', '"'}, want: io.ErrUnexpectedEOF},
		{name: "bad json", frame: []byte{0, 0, 0, 3, '{', '{', '{'}, code: ErrBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var r Request
			err := ReadMsg(bytes.NewReader(tc.frame), &r)
			if err == nil {
				t.Fatal("ReadMsg = nil, want error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("ReadMsg err = %v, want %v", err, tc.want)
			}
			if tc.code != "" && CodeOf(err) != tc.code {
				t.Fatalf("CodeOf(err) = %q, want %q", CodeOf(err), tc.code)
			}
		})
	}

	var r Request
	if err := ReadMsg(bytes.NewReader(nil), &r); !errors.Is(err, io.EOF) {
		t.Fatalf("ReadMsg(empty) = %v, want io.EOF", err)
	}
}

func TestWriteMsgTooLarge(t *testing.T) {
	big := strings.Repeat("a", MaxMsg)
	var buf bytes.Buffer
	err := WriteMsg(&buf, big)
	if CodeOf(err) != ErrBadRequest {
		t.Fatalf("WriteMsg(oversize) err = %v, want BAD_REQUEST", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("oversize frame wrote %d bytes, want 0", buf.Len())
	}
}

func TestGoldenJSON(t *testing.T) {
	sha := strings.Repeat("0", 64)

	entryGot, err := json.Marshal(Entry{Path: "dir/a.bin", Sha: Hash(sha), Size: 12})
	if err != nil {
		t.Fatalf("marshal Entry: %v", err)
	}
	entryWant := `{"path":"dir/a.bin","sha":"` + sha + `","size":12}`
	if string(entryGot) != entryWant {
		t.Errorf("Entry JSON = %s, want %s", entryGot, entryWant)
	}

	paramsGot, err := json.Marshal(BlobOpenParams{Sha: Hash(sha)})
	if err != nil {
		t.Fatalf("marshal BlobOpenParams: %v", err)
	}
	paramsWant := `{"sha":"` + sha + `"}`
	if string(paramsGot) != paramsWant {
		t.Errorf("BlobOpenParams JSON = %s, want %s (off/n must be omitted when zero)", paramsGot, paramsWant)
	}

	reqGot, err := json.Marshal(Request{V: ProtocolVersion, M: "ping", ID: 1})
	if err != nil {
		t.Fatalf("marshal Request: %v", err)
	}
	reqWant := `{"v":1,"m":"ping","id":1}`
	if string(reqGot) != reqWant {
		t.Errorf("Request JSON = %s, want %s", reqGot, reqWant)
	}

	errGot, err := json.Marshal(ErrorResponse{OK: false, Code: ErrNotFound, Msg: "no such sha"})
	if err != nil {
		t.Fatalf("marshal ErrorResponse: %v", err)
	}
	errWant := `{"ok":false,"code":"NOT_FOUND","msg":"no such sha"}`
	if string(errGot) != errWant {
		t.Errorf("ErrorResponse JSON = %s, want %s", errGot, errWant)
	}

	snap := ShareSnapshot{
		Version: "0123456789abcdef",
		Collections: []Collection{{
			Name:    "colA",
			Entries: []Entry{{Path: "a.bin", Sha: Hash(sha), Size: 1}},
		}},
	}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal ShareSnapshot: %v", err)
	}
	var back ShareSnapshot
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("unmarshal ShareSnapshot: %v", err)
	}
	if back.Version != snap.Version ||
		len(back.Collections) != 1 ||
		back.Collections[0].Name != "colA" ||
		len(back.Collections[0].Entries) != 1 ||
		back.Collections[0].Entries[0] != snap.Collections[0].Entries[0] {
		t.Errorf("ShareSnapshot round trip mismatch: %+v", back)
	}
}

func TestError(t *testing.T) {
	e := E(ErrNotFound, "sha %s", "abc")
	if e.Code != ErrNotFound || e.Msg != "sha abc" {
		t.Fatalf("E() = %+v", e)
	}
	if got := e.Error(); got != "NOT_FOUND: sha abc" {
		t.Errorf("Error() = %q", got)
	}
	if got := CodeOf(e); got != ErrNotFound {
		t.Errorf("CodeOf(e) = %q, want %q", got, ErrNotFound)
	}
	if got := CodeOf(fmt.Errorf("wrapped: %w", e)); got != ErrNotFound {
		t.Errorf("CodeOf(wrapped) = %q, want %q", got, ErrNotFound)
	}
	if got := CodeOf(errors.New("boom")); got != ErrInternal {
		t.Errorf("CodeOf(plain) = %q, want %q", got, ErrInternal)
	}
	if got := CodeOf(nil); got != "" {
		t.Errorf("CodeOf(nil) = %q, want empty", got)
	}
}
