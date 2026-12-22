package blob_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hana-ame/peerdrive/blob"
	"github.com/Hana-ame/peerdrive/core"
)

func openTestStore(t *testing.T) (*blob.Store, string) {
	t.Helper()
	root := t.TempDir()
	s, err := blob.Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, root
}

func hashOf(b []byte) core.Hash {
	sum := sha256.Sum256(b)
	return core.Hash(hex.EncodeToString(sum[:]))
}

func pattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31+7) + seed
	}
	return b
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return n
}

func TestRoundTrip(t *testing.T) {
	s, _ := openTestStore(t)
	for _, size := range []int{0, 100, 1 << 20, 10 << 20} {
		data := pattern(size, byte(size))
		wantSha := hashOf(data)
		sha, n, err := s.Put(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("Put(%d): %v", size, err)
		}
		if sha != wantSha || n != int64(size) {
			t.Fatalf("Put(%d) = (%s,%d), want (%s,%d)", size, sha, n, wantSha, size)
		}
		if !s.Has(sha) {
			t.Fatalf("Has(%d) = false", size)
		}
		info, err := s.Stat(sha)
		if err != nil {
			t.Fatalf("Stat(%d): %v", size, err)
		}
		if info.Sha != sha || info.Size != int64(size) || info.Name != "" || info.AddedAt == 0 {
			t.Fatalf("Stat(%d) = %+v", size, info)
		}
		rc, err := s.Open(sha, 0, 0)
		if err != nil {
			t.Fatalf("Open(%d): %v", size, err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read(%d): %v", size, err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("roundtrip(%d): content mismatch (%d bytes)", size, len(got))
		}
	}
}

func TestPutNamedAndDedupe(t *testing.T) {
	s, root := openTestStore(t)
	data := pattern(4096, 1)
	sha1, n1, err := s.PutNamed(bytes.NewReader(data), "a.txt")
	if err != nil {
		t.Fatalf("PutNamed: %v", err)
	}
	sha2, n2, err := s.PutNamed(bytes.NewReader(data), "b.txt")
	if err != nil {
		t.Fatalf("PutNamed second: %v", err)
	}
	if sha1 != sha2 || n1 != n2 {
		t.Fatalf("dedupe: (%s,%d) vs (%s,%d)", sha1, n1, sha2, n2)
	}
	info, err := s.Stat(sha1)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Name != "a.txt" || info.Size != int64(len(data)) {
		t.Fatalf("Stat after dedupe = %+v, want Name a.txt", info)
	}
	if got := countFiles(t, filepath.Join(root, "blobs")); got != 1 {
		t.Fatalf("blobs files = %d, want 1", got)
	}
	if des, err := os.ReadDir(filepath.Join(root, "tmp")); err != nil || len(des) != 0 {
		t.Fatalf("tmp after Put = %v (err %v), want empty", des, err)
	}
}

func TestRangeMatrix(t *testing.T) {
	s, _ := openTestStore(t)
	data := pattern(1000, 9)
	sha, _, err := s.Put(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	cases := []struct {
		name    string
		off, n  int64
		want    int
		wantErr core.ErrCode
	}{
		{"full-n0", 0, 0, 1000, ""},
		{"full-neg", 0, -1, 1000, ""},
		{"full-neg5", 0, -5, 1000, ""},
		{"head", 0, 10, 10, ""},
		{"middle", 100, 50, 50, ""},
		{"n-overflow", 0, 1 << 40, 1000, ""},
		{"clamp-tail", 500, 600, 500, ""},
		{"tail-n0", 999, 0, 1, ""},
		{"tail-n5", 999, 5, 1, ""},
		{"at-end", 1000, 0, 0, ""},
		{"at-end-n5", 1000, 5, 0, ""},
		{"off-too-big", 1001, 0, 0, core.ErrRange},
		{"off-negative", -1, 0, 0, core.ErrRange},
		{"off-big-neg-n", 1001, -1, 0, core.ErrRange},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc, err := s.Open(sha, tc.off, tc.n)
			if tc.wantErr != "" {
				if core.CodeOf(err) != tc.wantErr {
					t.Fatalf("Open(%d,%d) err = %v, want code %s", tc.off, tc.n, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Open(%d,%d): %v", tc.off, tc.n, err)
			}
			got, rerr := io.ReadAll(rc)
			cerr := rc.Close()
			if rerr != nil || cerr != nil {
				t.Fatalf("read/close: %v / %v", rerr, cerr)
			}
			if len(got) != tc.want {
				t.Fatalf("Open(%d,%d) got %d bytes, want %d", tc.off, tc.n, len(got), tc.want)
			}
			if !bytes.Equal(got, data[tc.off:tc.off+int64(tc.want)]) {
				t.Fatalf("Open(%d,%d) content mismatch", tc.off, tc.n)
			}
		})
	}
}

func TestInvalidHashNeverTouchesDisk(t *testing.T) {
	s, root := openTestStore(t)
	// 放一个 blobs 之外的诱饵文件；非法 sha 必须在拼路径前被拒。
	if err := os.WriteFile(filepath.Join(root, "evil"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := []core.Hash{
		"",
		"abc",
		"../evil",
		"../../etc/passwd",
		core.Hash(strings.Repeat("a", 63)),
		core.Hash(strings.Repeat("a", 65)),
		core.Hash(strings.Repeat("A", 64)),
		core.Hash(strings.Repeat("g", 64)),
		core.Hash(strings.Repeat("../", 21) + "ab"),
	}
	for _, h := range bad {
		rc, err := s.Open(h, 0, 0)
		if rc != nil {
			_ = rc.Close()
		}
		if core.CodeOf(err) != core.ErrBadRequest {
			t.Errorf("Open(%q) err = %v, want BAD_REQUEST", h, err)
		}
		if _, err := s.Stat(h); core.CodeOf(err) != core.ErrBadRequest {
			t.Errorf("Stat(%q) err = %v, want BAD_REQUEST", h, err)
		}
		if s.Has(h) {
			t.Errorf("Has(%q) = true, want false", h)
		}
	}
}

func TestMissingBlob(t *testing.T) {
	s, _ := openTestStore(t)
	sha := hashOf([]byte("never stored"))
	if s.Has(sha) {
		t.Fatal("Has = true for missing blob")
	}
	if _, err := s.Stat(sha); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("Stat missing err = %v, want NOT_FOUND", err)
	}
	if rc, err := s.Open(sha, 0, 0); core.CodeOf(err) != core.ErrNotFound {
		if rc != nil {
			_ = rc.Close()
		}
		t.Fatalf("Open missing err = %v, want NOT_FOUND", err)
	}
	// 合法但未入库的 sha 不能穿越到别的目录。
	if _, err := s.Open(core.Hash(strings.Repeat("f", 64)), 0, 0); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("Open missing2 err = %v, want NOT_FOUND", err)
	}
}

func TestConcurrentPutSameContent(t *testing.T) {
	s, root := openTestStore(t)
	data := pattern(256<<10, 3)
	wantSha := hashOf(data)
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var (
				sha core.Hash
				n   int64
				err error
			)
			if i%2 == 0 {
				sha, n, err = s.Put(bytes.NewReader(data))
			} else {
				sha, n, err = s.PutNamed(bytes.NewReader(data), "same.bin")
			}
			if err != nil {
				errs <- err
				return
			}
			if sha != wantSha || n != int64(len(data)) {
				errs <- core.E(core.ErrInternal, "worker %d: got (%s,%d)", i, sha, n)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Put: %v", err)
	}
	info, err := s.Stat(wantSha)
	if err != nil {
		t.Fatalf("Stat after concurrent Put: %v", err)
	}
	if info.Size != int64(len(data)) {
		t.Fatalf("Stat size = %d, want %d", info.Size, len(data))
	}
	rc, err := s.Open(wantSha, 0, 0)
	if err != nil {
		t.Fatalf("Open after concurrent Put: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, data) {
		t.Fatal("content mismatch after concurrent Put")
	}
	if got := countFiles(t, filepath.Join(root, "blobs")); got != 1 {
		t.Fatalf("blobs files = %d, want 1", got)
	}
}

func TestSQLiteDBFile(t *testing.T) {
	s, root := openTestStore(t)
	if _, _, err := s.Put(bytes.NewReader(pattern(128, 1))); err != nil {
		t.Fatalf("Put: %v", err)
	}
	hdr, err := os.ReadFile(filepath.Join(root, "blob.db"))
	if err != nil {
		t.Fatalf("blob.db not created: %v", err)
	}
	if len(hdr) < 16 || string(hdr[:16]) != "SQLite format 3\x00" {
		t.Fatalf("blob.db header = %q, want SQLite format 3", hdr)
	}
}

func TestReopenPersistsIndex(t *testing.T) {
	root := t.TempDir()
	s1, err := blob.Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	data := pattern(2048, 5)
	sha, _, err := s1.PutNamed(bytes.NewReader(data), "keep.txt")
	if err != nil {
		t.Fatalf("PutNamed: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	s2, err := blob.Open(root)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	info, err := s2.Stat(sha)
	if err != nil {
		t.Fatalf("Stat after reopen: %v", err)
	}
	if info.Name != "keep.txt" || info.Size != int64(len(data)) || info.AddedAt == 0 {
		t.Fatalf("Stat after reopen = %+v", info)
	}
}

func assertBlobGone(t *testing.T, s *blob.Store, sha core.Hash) {
	t.Helper()
	if s.Has(sha) {
		t.Fatalf("Has(%s) = true, want false", sha)
	}
	if _, err := s.Stat(sha); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("Stat(%s) err = %v, want NOT_FOUND", sha, err)
	}
	rc, err := s.Open(sha, 0, 0)
	if rc != nil {
		_ = rc.Close()
	}
	if core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("Open(%s) err = %v, want NOT_FOUND", sha, err)
	}
}

func TestUnregisteredExternalFileNotAccessible(t *testing.T) {
	s, _ := openTestStore(t)
	p := filepath.Join(t.TempDir(), "secret.bin")
	data := []byte("only readable after PutRef")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	assertBlobGone(t, s, hashOf(data))
}

func TestPutRefZeroCopyAndRange(t *testing.T) {
	s, root := openTestStore(t)
	p := filepath.Join(t.TempDir(), "movie.bin")
	data := pattern(4096, 11)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sha, n, err := s.PutRef(p, "movie.bin")
	if err != nil {
		t.Fatalf("PutRef: %v", err)
	}
	if sha != hashOf(data) || n != int64(len(data)) {
		t.Fatalf("PutRef = (%s,%d), want (%s,%d)", sha, n, hashOf(data), len(data))
	}
	if got := countFiles(t, filepath.Join(root, "blobs")); got != 0 {
		t.Fatalf("blobs files = %d, want 0 (zero-copy ref)", got)
	}
	if des, err := os.ReadDir(filepath.Join(root, "tmp")); err != nil || len(des) != 0 {
		t.Fatalf("tmp after PutRef = %v (err %v), want empty", des, err)
	}
	wantPath, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	info, err := s.Stat(sha)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Sha != sha || info.Size != n || info.Name != "movie.bin" || info.ExtPath != wantPath || info.AddedAt == 0 {
		t.Fatalf("Stat ref = %+v, want ExtPath %q", info, wantPath)
	}
	if !s.Has(sha) {
		t.Fatal("Has(ref) = false")
	}
	rc, err := s.Open(sha, 0, 0)
	if err != nil {
		t.Fatalf("Open full: %v", err)
	}
	got, rerr := io.ReadAll(rc)
	cerr := rc.Close()
	if rerr != nil || cerr != nil || !bytes.Equal(got, data) {
		t.Fatalf("full read mismatch: len=%d rerr=%v cerr=%v", len(got), rerr, cerr)
	}
	rc, err = s.Open(sha, 100, 50)
	if err != nil {
		t.Fatalf("Open range: %v", err)
	}
	got, _ = io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, data[100:150]) {
		t.Fatal("range read mismatch")
	}
	rc, err = s.Open(sha, int64(len(data)-10), 0)
	if err != nil {
		t.Fatalf("Open tail: %v", err)
	}
	got, _ = io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, data[len(data)-10:]) {
		t.Fatal("tail read mismatch")
	}
	if rc, err := s.Open(sha, int64(len(data))+1, 0); core.CodeOf(err) != core.ErrRange {
		if rc != nil {
			_ = rc.Close()
		}
		t.Fatalf("Open out of range err = %v, want RANGE", err)
	}
}

func TestPutRefRejectsChangedOrMissingSource(t *testing.T) {
	s, _ := openTestStore(t)
	dir := t.TempDir()
	baseTime := time.Unix(1700000000, 0)

	mtimePath := filepath.Join(dir, "mtime.bin")
	data := []byte("hello world")
	if err := os.WriteFile(mtimePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(mtimePath, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}
	sha, _, err := s.PutRef(mtimePath, "mtime.bin")
	if err != nil {
		t.Fatalf("PutRef mtime: %v", err)
	}
	if err := os.WriteFile(mtimePath, []byte("HELLO WORLD"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(mtimePath, baseTime.Add(10*time.Second), baseTime.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	assertBlobGone(t, s, sha)

	sizePath := filepath.Join(dir, "size.bin")
	if err := os.WriteFile(sizePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sizePath, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}
	shaSize, _, err := s.PutRef(sizePath, "size.bin")
	if err != nil {
		t.Fatalf("PutRef size: %v", err)
	}
	if err := os.WriteFile(sizePath, append(append([]byte{}, data...), 'x'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sizePath, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}
	assertBlobGone(t, s, shaSize)

	removePath := filepath.Join(dir, "remove.bin")
	if err := os.WriteFile(removePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	shaRemove, _, err := s.PutRef(removePath, "remove.bin")
	if err != nil {
		t.Fatalf("PutRef remove: %v", err)
	}
	if err := os.Remove(removePath); err != nil {
		t.Fatal(err)
	}
	assertBlobGone(t, s, shaRemove)
}

func TestPutRefCASPrecedenceAndDedupe(t *testing.T) {
	s, _ := openTestStore(t)
	dir := t.TempDir()

	// PutRef then Put same bytes: CAS wins, ext path cleared, deleting source still works.
	dataA := []byte("cas wins")
	pA := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(pA, dataA, 0o600); err != nil {
		t.Fatal(err)
	}
	shaA, _, err := s.PutRef(pA, "a.bin")
	if err != nil {
		t.Fatalf("PutRef A: %v", err)
	}
	if _, _, err := s.Put(bytes.NewReader(dataA)); err != nil {
		t.Fatalf("Put A: %v", err)
	}
	infoA, err := s.Stat(shaA)
	if err != nil {
		t.Fatalf("Stat A: %v", err)
	}
	if infoA.ExtPath != "" {
		t.Fatalf("Stat A ExtPath = %q, want empty after CAS Put", infoA.ExtPath)
	}
	if err := os.Remove(pA); err != nil {
		t.Fatal(err)
	}
	if !s.Has(shaA) {
		t.Fatal("Has A = false after CAS Put")
	}

	// Put then PutRef same bytes: CAS record is preserved; deleting source still works.
	dataB := []byte("cas already exists")
	pB := filepath.Join(dir, "b.bin")
	if err := os.WriteFile(pB, dataB, 0o600); err != nil {
		t.Fatal(err)
	}
	shaB, _, err := s.Put(bytes.NewReader(dataB))
	if err != nil {
		t.Fatalf("Put B: %v", err)
	}
	refShaB, _, err := s.PutRef(pB, "b.bin")
	if err != nil {
		t.Fatalf("PutRef B: %v", err)
	}
	if refShaB != shaB {
		t.Fatalf("PutRef B sha = %s, want %s", refShaB, shaB)
	}
	if err := os.Remove(pB); err != nil {
		t.Fatal(err)
	}
	if !s.Has(shaB) {
		t.Fatal("Has B = false after CAS Put + external PutRef")
	}
	infoB, err := s.Stat(shaB)
	if err != nil {
		t.Fatalf("Stat B: %v", err)
	}
	if infoB.ExtPath != "" {
		t.Fatalf("Stat B ExtPath = %q, want empty (CAS priority)", infoB.ExtPath)
	}

	// Two external paths with same content: last PutRef wins; removing it hides the blob.
	dataC := []byte("same ref content")
	pC1 := filepath.Join(dir, "c1.bin")
	pC2 := filepath.Join(dir, "c2.bin")
	if err := os.WriteFile(pC1, dataC, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pC2, dataC, 0o600); err != nil {
		t.Fatal(err)
	}
	shaC1, _, err := s.PutRef(pC1, "c1.bin")
	if err != nil {
		t.Fatalf("PutRef C1: %v", err)
	}
	shaC2, _, err := s.PutRef(pC2, "c2.bin")
	if err != nil {
		t.Fatalf("PutRef C2: %v", err)
	}
	if shaC1 != shaC2 {
		t.Fatalf("same-content refs: %s vs %s", shaC1, shaC2)
	}
	if err := os.Remove(pC1); err != nil {
		t.Fatal(err)
	}
	if !s.Has(shaC1) {
		t.Fatal("Has C = false after removing old ref path")
	}
	if err := os.Remove(pC2); err != nil {
		t.Fatal(err)
	}
	assertBlobGone(t, s, shaC1)
}

func TestPutRefRejectsDirectory(t *testing.T) {
	s, _ := openTestStore(t)
	if _, _, err := s.PutRef(t.TempDir(), "dir"); core.CodeOf(err) != core.ErrBadRequest {
		t.Fatalf("PutRef(dir) err = %v, want BAD_REQUEST", err)
	}
}
