package api

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// ---- fakes implementing the api ports ----

type fakeStore struct {
	mu         sync.Mutex
	blobs      map[core.Hash][]byte
	putRefArgs []string
}

func newFakeStore() *fakeStore { return &fakeStore{blobs: make(map[core.Hash][]byte)} }

func (f *fakeStore) Put(r io.Reader) (core.Hash, int64, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256(b)
	h := core.Hash(hex.EncodeToString(sum[:]))
	f.mu.Lock()
	f.blobs[h] = b
	f.mu.Unlock()
	return h, int64(len(b)), nil
}

func (f *fakeStore) PutRef(filePath, _ string) (core.Hash, int64, error) {
	f.mu.Lock()
	f.putRefArgs = append(f.putRefArgs, filePath)
	f.mu.Unlock()
	file, err := os.Open(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", 0, core.E(core.ErrNotFound, "localPath: %v", err)
		}
		return "", 0, core.E(core.ErrBadRequest, "localPath: %v", err)
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return "", 0, core.E(core.ErrBadRequest, "localPath: %v", err)
	}
	if !st.Mode().IsRegular() {
		return "", 0, core.E(core.ErrBadRequest, "localPath is not a regular file")
	}
	b, err := io.ReadAll(file)
	if err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256(b)
	h := core.Hash(hex.EncodeToString(sum[:]))
	f.mu.Lock()
	f.blobs[h] = append([]byte(nil), b...)
	f.mu.Unlock()
	return h, int64(len(b)), nil
}

func (f *fakeStore) Open(sha core.Hash, off, n int64) (io.ReadCloser, error) {
	f.mu.Lock()
	b, ok := f.blobs[sha]
	f.mu.Unlock()
	if !ok {
		return nil, core.E(core.ErrNotFound, "blob not found")
	}
	size := int64(len(b))
	if off < 0 || off > size {
		return nil, core.E(core.ErrRange, "offset out of range")
	}
	if n <= 0 || off+n > size {
		n = size - off
	}
	chunk := append([]byte(nil), b[off:off+n]...)
	return io.NopCloser(strings.NewReader(string(chunk))), nil
}

func shaOf(s string) core.Hash {
	sum := sha256.Sum256([]byte(s))
	return core.Hash(hex.EncodeToString(sum[:]))
}

type fakeKey struct{ id string }

func (k fakeKey) NodeID() string { return k.id }

type fakeGate struct {
	mu        sync.Mutex
	lastScope string
	lastTTL   time.Duration
}

func (g *fakeGate) IssueToken(scope string, ttl time.Duration) (string, error) {
	g.mu.Lock()
	g.lastScope = scope
	g.lastTTL = ttl
	g.mu.Unlock()
	return "tok." + scope, nil
}

type fakeLib struct {
	mu   sync.Mutex
	cols map[string]core.Collection
}

func newFakeLib() *fakeLib { return &fakeLib{cols: make(map[string]core.Collection)} }

func (f *fakeLib) PutCollection(c core.Collection) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	entries := append([]core.Entry(nil), c.Entries...)
	if entries == nil {
		entries = []core.Entry{}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	c.Entries = entries
	f.cols[c.Name] = c
	return nil
}

func (f *fakeLib) AddEntry(collection string, e core.Entry) (core.Collection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.cols[collection]
	if !ok {
		c = core.Collection{Name: collection, Entries: []core.Entry{}}
	}
	replaced := false
	for i := range c.Entries {
		if c.Entries[i].Path == e.Path {
			c.Entries[i] = e
			replaced = true
			break
		}
	}
	if !replaced {
		c.Entries = append(c.Entries, e)
	}
	sort.Slice(c.Entries, func(i, j int) bool { return c.Entries[i].Path < c.Entries[j].Path })
	f.cols[collection] = c
	return c, nil
}

func (f *fakeLib) GetCollection(name string) (core.Collection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.cols[name]
	if !ok {
		return core.Collection{}, core.E(core.ErrNotFound, "collection %q", name)
	}
	return c, nil
}

func (f *fakeLib) ListCollections() ([]core.Collection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]core.Collection, 0, len(f.cols))
	for _, c := range f.cols {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *fakeLib) DeleteCollection(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.cols[name]; !ok {
		return core.E(core.ErrNotFound, "collection %q", name)
	}
	delete(f.cols, name)
	return nil
}

func (f *fakeLib) SafeDest(outDir, entryPath string) (string, error) {
	if entryPath == "" || strings.HasPrefix(entryPath, "/") || strings.Contains(entryPath, "..") {
		return "", core.E(core.ErrBadRequest, "unsafe entry path %q", entryPath)
	}
	return filepath.Join(outDir, filepath.FromSlash(entryPath)), nil
}

// ValidScope 满足 api.ScopeValidator（发布 token 前校验 scope）：""/all 通过，其余合集必须存在。
func (f *fakeLib) ValidScope(scope string) error {
	if scope == "" || scope == "all" {
		return nil
	}
	name := scope
	if i := strings.IndexByte(scope, '/'); i >= 0 {
		name = scope[:i]
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.cols[name]; !ok {
		return core.E(core.ErrNotFound, "collection %q", name)
	}
	return nil
}

// fakeRevoker 满足 api.TokenRevoker：记录被吊销的 token。
type fakeRevoker struct {
	mu      sync.Mutex
	revoked []string
}

func (r *fakeRevoker) RevokeToken(tok string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revoked = append(r.revoked, tok)
	return nil
}

type fakeRemote struct {
	entry    core.Entry
	err      error
	mu       sync.Mutex
	gotURI   string
	gotPath  string
	releases atomic.Int32
}

func (f *fakeRemote) Resolve(ctx context.Context, uri, path string) (PeerEntry, error) {
	f.mu.Lock()
	f.gotURI = uri
	f.gotPath = path
	f.mu.Unlock()
	if f.err != nil {
		return PeerEntry{}, f.err
	}
	return PeerEntry{Entry: f.entry, Release: func() { f.releases.Add(1) }}, nil
}

type savedCall struct {
	path  string
	entry core.Entry
	dst   string
}

type fakeTransfer struct {
	mu    sync.Mutex
	seq   int
	jobs  map[string]Job
	order []string
	chans map[string]chan struct{}
	saved []savedCall
}

func newFakeTransfer() *fakeTransfer {
	return &fakeTransfer{jobs: make(map[string]Job), chans: make(map[string]chan struct{})}
}

func (f *fakeTransfer) Save(ctx context.Context, jobPath string, entry core.Entry, dst string) (string, error) {
	f.mu.Lock()
	f.seq++
	id := fmt.Sprintf("job-%d", f.seq)
	f.jobs[id] = Job{ID: id, Path: jobPath, Sha: entry.Sha, Size: entry.Size, State: "queued", Dst: dst}
	f.order = append(f.order, id)
	f.saved = append(f.saved, savedCall{path: jobPath, entry: entry, dst: dst})
	ch := make(chan struct{})
	f.chans[id] = ch
	f.mu.Unlock()
	go func() {
		f.mu.Lock()
		j := f.jobs[id]
		j.State = "done"
		j.Done = j.Size
		f.jobs[id] = j
		f.mu.Unlock()
		close(ch)
	}()
	return id, nil
}

func (f *fakeTransfer) List() []Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Job, 0, len(f.order))
	for _, id := range f.order {
		out = append(out, f.jobs[id])
	}
	return out
}

func (f *fakeTransfer) Cancel(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[id]
	if !ok {
		return core.E(core.ErrNotFound, "job %q", id)
	}
	j.State = "canceled"
	f.jobs[id] = j
	return nil
}

func (f *fakeTransfer) Wait(ctx context.Context, id string) (Job, error) {
	f.mu.Lock()
	ch, ok := f.chans[id]
	f.mu.Unlock()
	if !ok {
		return Job{}, core.E(core.ErrNotFound, "job %q", id)
	}
	select {
	case <-ch:
	case <-ctx.Done():
		return Job{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.jobs[id], nil
}

// ---- test harness ----

const testNodeID = "0123456789abcdef0123456789abcdef"

type testEnv struct {
	srv    *Server
	hub    *Hub
	key    *fakeKey
	gate   *fakeGate
	store  *fakeStore
	lib    *fakeLib
	tm     *fakeTransfer
	remote *fakeRemote
}

func newTestEnv(token string) *testEnv {
	e := &testEnv{
		hub:    NewHub(),
		key:    &fakeKey{id: testNodeID},
		gate:   &fakeGate{},
		store:  newFakeStore(),
		lib:    newFakeLib(),
		tm:     newFakeTransfer(),
		remote: &fakeRemote{},
	}
	e.srv = New(Deps{
		Key:      e.key,
		Gate:     e.gate,
		Store:    e.store,
		Lib:      e.lib,
		Transfer: e.tm,
		Remote:   e.remote,
		NodeInfo: func() NodeStatus {
			return NodeStatus{
				Proto:      "quic",
				Caps:       []string{"sha256", "range"},
				Signal:     "wss://signal.example/peerjs",
				DirectAddr: "203.0.113.5:4000",
				SecretSet:  true,
			}
		},
		Token: token,
		Hub:   e.hub,
	})
	return e
}

func doJSON(t *testing.T, h http.Handler, method, target, body, remote string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rd)
	req.RemoteAddr = remote
	if body != "" && hdr == nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// ---- tests ----

func TestIngestCollectionsShareFlow(t *testing.T) {
	e := newTestEnv("")
	h := e.srv.Handler()
	const loop = "127.0.0.1:40000"

	// POST /api/ingest raw body → blob.Put + library.AddEntry
	rec := doJSON(t, h, http.MethodPost, "/api/ingest?collection=colA&path=dir/a.bin", "hello", loop,
		map[string]string{"Content-Type": "application/octet-stream"})
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var ing ingestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &ing); err != nil {
		t.Fatalf("decode ingest: %v", err)
	}
	if ing.Sha != shaOf("hello") || ing.Size != 5 {
		t.Fatalf("ingest = %+v, want sha %s size 5", ing, shaOf("hello"))
	}

	// GET /api/collections
	rec = doJSON(t, h, http.MethodGet, "/api/collections", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list collections status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var cols collectionsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cols); err != nil {
		t.Fatalf("decode collections: %v", err)
	}
	if len(cols.Collections) != 1 || cols.Collections[0].Name != "colA" || len(cols.Collections[0].Entries) != 1 {
		t.Fatalf("collections = %+v", cols.Collections)
	}
	entry := cols.Collections[0].Entries[0]
	if entry.Path != "dir/a.bin" || entry.Sha != ing.Sha || entry.Size != 5 {
		t.Fatalf("entry = %+v", entry)
	}

	// GET /api/collections/colA
	rec = doJSON(t, h, http.MethodGet, "/api/collections/colA", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get collection status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var one collectionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &one); err != nil {
		t.Fatalf("decode collection: %v", err)
	}
	if one.Collection.Name != "colA" {
		t.Fatalf("collection name = %q", one.Collection.Name)
	}

	// POST /api/share/token
	rec = doJSON(t, h, http.MethodPost, "/api/share/token", `{"scope":"colA","ttlSec":3600}`, loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("token status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var tok tokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tok); err != nil {
		t.Fatalf("decode token: %v", err)
	}
	if tok.Token != "tok.colA" {
		t.Fatalf("token = %q", tok.Token)
	}
	if !strings.HasPrefix(tok.URI, "p2pdrive://"+testNodeID+"?") || !strings.Contains(tok.URI, "t=tok.colA") ||
		!strings.Contains(tok.URI, "s=") || !strings.Contains(tok.URI, "d=") {
		t.Fatalf("token uri = %q", tok.URI)
	}
	if e.gate.lastScope != "colA" || e.gate.lastTTL != time.Hour {
		t.Fatalf("gate got scope=%q ttl=%s", e.gate.lastScope, e.gate.lastTTL)
	}

	// GET /api/node
	rec = doJSON(t, h, http.MethodGet, "/api/node", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("node status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var nr nodeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &nr); err != nil {
		t.Fatalf("decode node: %v", err)
	}
	if nr.NodeID != testNodeID || nr.Proto != "quic" || !nr.SecretSet || len(nr.Caps) != 2 {
		t.Fatalf("node = %+v", nr)
	}
	if nr.Signal == "" || nr.DirectAddr == "" {
		t.Fatalf("node signal/direct missing: %+v", nr)
	}
	if !strings.HasPrefix(nr.Invite, "p2pdrive://"+testNodeID) {
		t.Fatalf("node invite = %q", nr.Invite)
	}
}

func TestIngestLocalPath(t *testing.T) {
	e := newTestEnv("")
	h := e.srv.Handler()
	const loop = "127.0.0.1:40010"

	p := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}

	body, err := json.Marshal(ingestRequest{LocalPath: p, Collection: "c1", Path: "docs/note.txt"})
	if err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, h, http.MethodPost, "/api/ingest", string(body), loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("json ingest status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var ing ingestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &ing); err != nil {
		t.Fatal(err)
	}
	if ing.Sha != shaOf("abc") || ing.Size != 3 {
		t.Fatalf("ingest = %+v", ing)
	}
	c, err := e.lib.GetCollection("c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Entries) != 1 || c.Entries[0].Path != "docs/note.txt" || c.Entries[0].Sha != shaOf("abc") {
		t.Fatalf("collection = %+v", c)
	}

	// path omitted → base name of localPath
	body2, err := json.Marshal(ingestRequest{LocalPath: p, Collection: "c2"})
	if err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/ingest", string(body2), loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("json ingest (default path) status = %d, body = %s", rec.Code, rec.Body.String())
	}
	c2, err := e.lib.GetCollection("c2")
	if err != nil {
		t.Fatal(err)
	}
	if len(c2.Entries) != 1 || c2.Entries[0].Path != "note.txt" {
		t.Fatalf("collection c2 = %+v", c2)
	}
	if len(e.store.putRefArgs) != 2 {
		t.Fatalf("localPath ingest used PutRef %d times, want 2", len(e.store.putRefArgs))
	}
}

func TestPutGetDeleteCollection(t *testing.T) {
	e := newTestEnv("")
	h := e.srv.Handler()
	const loop = "127.0.0.1:40011"
	sha := shaOf("x")

	body := fmt.Sprintf(`{"entries":[{"path":"b.bin","sha":"%s","size":1},{"path":"a.bin","sha":"%s","size":1}]}`, sha, sha)
	rec := doJSON(t, h, http.MethodPut, "/api/collections/c2", body, loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("put collection status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var put collectionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &put); err != nil {
		t.Fatal(err)
	}
	if put.Collection.Name != "c2" || len(put.Collection.Entries) != 2 {
		t.Fatalf("put collection = %+v", put.Collection)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/collections/c2", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get collection status = %d", rec.Code)
	}

	rec = doJSON(t, h, http.MethodDelete, "/api/collections/c2", "", loop, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete collection status = %d, body = %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodGet, "/api/collections/c2", "", loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get deleted collection status = %d, want 404", rec.Code)
	}
	var env errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if env.Error.Code != core.ErrNotFound {
		t.Fatalf("error code = %q, want NOT_FOUND", env.Error.Code)
	}
}

func TestDownloadCollectionEntry(t *testing.T) {
	e := newTestEnv("")
	h := e.srv.Handler()
	const loop = "127.0.0.1:40017"

	rec := doJSON(t, h, http.MethodPost, "/api/ingest?collection=media&path=dir/hello.txt", "hello world", loop,
		map[string]string{"Content-Type": "application/octet-stream"})
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Full download: browser-facing attachment headers + exact bytes.
	rec = doJSON(t, h, http.MethodGet, "/api/collections/media/download?path=dir%2Fhello.txt", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("download status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != "hello world" {
		t.Fatalf("download body = %q, want hello world", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") || !strings.Contains(got, "hello.txt") {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "11" {
		t.Fatalf("Content-Length = %q, want 11", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("Accept-Ranges = %q, want bytes", got)
	}

	// Byte range for resumable browser downloads.
	rec = doJSON(t, h, http.MethodGet, "/api/collections/media/download?path=dir%2Fhello.txt", "", loop,
		map[string]string{"Range": "bytes=0-4"})
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "hello" {
		t.Fatalf("range status = %d body = %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 0-4/11" {
		t.Fatalf("Content-Range = %q", got)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/collections/media/download?path=dir%2Fhello.txt", "", loop,
		map[string]string{"Range": "bytes=6-"})
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "world" {
		t.Fatalf("suffix range status = %d body = %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/collections/media/download?path=dir%2Fhello.txt", "", loop,
		map[string]string{"Range": "bytes=-5"})
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "world" {
		t.Fatalf("tail range status = %d body = %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/collections/media/download?path=dir%2Fhello.txt", "", loop,
		map[string]string{"Range": "bytes=99-"})
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("bad range status = %d, want 416", rec.Code)
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes */11" {
		t.Fatalf("416 Content-Range = %q", got)
	}

	// HEAD returns headers only.
	rec = doJSON(t, h, http.MethodHead, "/api/collections/media/download?path=dir%2Fhello.txt", "", loop, nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD status = %d body len = %d", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Length"); got != "11" {
		t.Fatalf("HEAD Content-Length = %q", got)
	}

	// Missing path / unknown entry / unknown collection / missing blob.
	rec = doJSON(t, h, http.MethodGet, "/api/collections/media/download", "", loop, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing path status = %d, want 400", rec.Code)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/collections/media/download?path=nope.txt", "", loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown entry status = %d, want 404", rec.Code)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/collections/nope/download?path=dir%2Fhello.txt", "", loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown collection status = %d, want 404", rec.Code)
	}
	if _, err := e.lib.AddEntry("broken", core.Entry{Path: "gone.bin", Sha: shaOf("gone"), Size: 4}); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/collections/broken/download?path=gone.bin", "", loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing blob status = %d, want 404", rec.Code)
	}

	// Download still needs admin auth when a token is configured.
	locked := newTestEnv("s3cret")
	lh := locked.srv.Handler()
	rec = doJSON(t, lh, http.MethodPost, "/api/ingest?collection=media&path=a.bin", "abc", loop,
		map[string]string{"Content-Type": "application/octet-stream", "Authorization": "Bearer s3cret"})
	if rec.Code != http.StatusOK {
		t.Fatalf("locked ingest status = %d, body = %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, lh, http.MethodGet, "/api/collections/media/download?path=a.bin", "", loop, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated download status = %d, want 401", rec.Code)
	}
	rec = doJSON(t, lh, http.MethodGet, "/api/collections/media/download?path=a.bin", "", loop,
		map[string]string{"Authorization": "Bearer s3cret"})
	if rec.Code != http.StatusOK || rec.Body.String() != "abc" {
		t.Fatalf("authenticated download status = %d body = %q", rec.Code, rec.Body.String())
	}
}

func TestDownloadTransferDestination(t *testing.T) {
	e := newTestEnv("")
	h := e.srv.Handler()
	const loop = "127.0.0.1:40018"

	dst := filepath.Join(t.TempDir(), "movie.bin")
	if err := os.WriteFile(dst, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.tm.mu.Lock()
	e.tm.jobs["t1"] = Job{ID: "t1", Path: "media/movie.bin", Size: 10, Done: 10, State: "done", Dst: dst}
	e.tm.jobs["t2"] = Job{ID: "t2", Path: "media/running.bin", State: "running", Dst: dst}
	e.tm.order = append(e.tm.order, "t1", "t2")
	e.tm.mu.Unlock()

	rec := doJSON(t, h, http.MethodGet, "/api/transfers/t1/download", "", loop, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "0123456789" {
		t.Fatalf("transfer download status = %d body = %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") || !strings.Contains(got, "movie.bin") {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "10" {
		t.Fatalf("Content-Length = %q", got)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/transfers/t1/download", "", loop, map[string]string{"Range": "bytes=2-5"})
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "2345" {
		t.Fatalf("range status = %d body = %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 2-5/10" {
		t.Fatalf("Content-Range = %q", got)
	}

	rec = doJSON(t, h, http.MethodHead, "/api/transfers/t1/download", "", loop, nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") != "10" {
		t.Fatalf("HEAD status = %d body = %d len = %s", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Length"))
	}

	rec = doJSON(t, h, http.MethodGet, "/api/transfers/t2/download", "", loop, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("running transfer status = %d, want 400", rec.Code)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/transfers/nope/download", "", loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown transfer status = %d, want 404", rec.Code)
	}
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/transfers/t1/download", "", loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing destination status = %d, want 404", rec.Code)
	}
}

func TestAuthToken(t *testing.T) {
	e := newTestEnv("s3cret")
	h := e.srv.Handler()
	const loop = "127.0.0.1:40012"

	// no credentials
	rec := doJSON(t, h, http.MethodGet, "/api/node", "", loop, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token status = %d, want 401", rec.Code)
	}

	// wrong bearer
	rec = doJSON(t, h, http.MethodGet, "/api/node", "", loop, map[string]string{"Authorization": "Bearer wrong"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong bearer status = %d, want 401", rec.Code)
	}

	// right bearer
	rec = doJSON(t, h, http.MethodGet, "/api/node", "", loop, map[string]string{"Authorization": "Bearer s3cret"})
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer status = %d, want 200", rec.Code)
	}

	// right ?token= also plants the cookie for console sub-resources
	rec = doJSON(t, h, http.MethodGet, "/api/node?token=s3cret", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("query token status = %d, want 200", rec.Code)
	}
	found := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == tokenCookie && c.Value == "s3cret" {
			found = true
		}
	}
	if !found {
		t.Fatal("token cookie was not set after ?token= auth")
	}

	// cookie-only request
	req := httptest.NewRequest(http.MethodGet, "/api/node", nil)
	req.RemoteAddr = loop
	req.AddCookie(&http.Cookie{Name: tokenCookie, Value: "s3cret"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("cookie status = %d, want 200", rec.Code)
	}
}

func TestNonLoopbackWithoutTokenForbidden(t *testing.T) {
	e := newTestEnv("")
	h := e.srv.Handler()

	rec := doJSON(t, h, http.MethodGet, "/api/node", "", "192.0.2.10:5555", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback status = %d, want 403", rec.Code)
	}
	var env errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if env.Error.Code != core.ErrUnauthorized {
		t.Fatalf("error code = %q, want UNAUTHORIZED", env.Error.Code)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/node", "", "127.0.0.1:5555", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("loopback status = %d, want 200", rec.Code)
	}
}

func TestServeRefusesNonLoopbackWithoutToken(t *testing.T) {
	s := New(Deps{Addr: "0.0.0.0:0"})
	if err := s.Serve(context.Background()); err == nil {
		t.Fatal("Serve(0.0.0.0:0, no token) = nil, want error")
	}
}

func TestServeGracefulShutdown(t *testing.T) {
	s := New(Deps{Addr: "127.0.0.1:0", Token: "t"})
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- s.Serve(ctx) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Serve = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return after cancel")
	}
}

func TestErrorsAndValidation(t *testing.T) {
	e := newTestEnv("")
	h := e.srv.Handler()
	const loop = "127.0.0.1:40013"

	// bad JSON → 400 BAD_REQUEST
	rec := doJSON(t, h, http.MethodPost, "/api/share/token", "{", loop, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json status = %d, want 400", rec.Code)
	}

	// removed /api/share routes → 404 NOT_FOUND
	rec = doJSON(t, h, http.MethodGet, "/api/share", "", loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/share status = %d, want 404", rec.Code)
	}
	rec = doJSON(t, h, http.MethodPut, "/api/share", `{"roots":[]}`, loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("PUT /api/share status = %d, want 404", rec.Code)
	}

	// ingest with collection but no path → 400
	rec = doJSON(t, h, http.MethodPost, "/api/ingest?collection=colA", "x", loop,
		map[string]string{"Content-Type": "application/octet-stream"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("ingest missing path status = %d, want 400", rec.Code)
	}

	// unknown route → JSON 404
	rec = doJSON(t, h, http.MethodGet, "/api/nope", "", loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown route status = %d, want 404", rec.Code)
	}
	var env errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode 404 body: %v", err)
	}
	if env.Error.Code != core.ErrNotFound {
		t.Fatalf("404 code = %q", env.Error.Code)
	}

	// transfers: missing fields → 400
	rec = doJSON(t, h, http.MethodPost, "/api/transfers", `{"uri":"p2pdrive://x"}`, loop, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("transfer missing fields status = %d, want 400", rec.Code)
	}

	// transfers: bad scheme → 400
	rec = doJSON(t, h, http.MethodPost, "/api/transfers", `{"uri":"http://x","path":"a","out":"/tmp"}`, loop, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("transfer bad scheme status = %d, want 400", rec.Code)
	}

	// cancel unknown job → 404
	rec = doJSON(t, h, http.MethodDelete, "/api/transfers/nope", "", loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cancel unknown job status = %d, want 404", rec.Code)
	}
}

func TestTransfersFlow(t *testing.T) {
	e := newTestEnv("")
	e.remote.entry = core.Entry{Path: "dir/f.bin", Sha: shaOf("payload"), Size: 7}
	h := e.srv.Handler()
	const loop = "127.0.0.1:40014"
	out := t.TempDir()

	payload, err := json.Marshal(transferRequest{URI: "p2pdrive://" + testNodeID + "?d=127.0.0.1%3A9", Path: "colA/dir/f.bin", Out: out})
	if err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, h, http.MethodPost, "/api/transfers", string(payload), loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("create transfer status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var tr transferResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}
	if tr.ID == "" {
		t.Fatal("empty job id")
	}

	e.remote.mu.Lock()
	gotURI, gotPath := e.remote.gotURI, e.remote.gotPath
	e.remote.mu.Unlock()
	if gotPath != "colA/dir/f.bin" || !strings.HasPrefix(gotURI, "p2pdrive://") {
		t.Fatalf("remote got uri=%q path=%q", gotURI, gotPath)
	}

	e.tm.mu.Lock()
	savedN := len(e.tm.saved)
	var call savedCall
	if savedN > 0 {
		call = e.tm.saved[0]
	}
	e.tm.mu.Unlock()
	if savedN != 1 {
		t.Fatalf("saved calls = %d, want 1", savedN)
	}
	if call.path != "colA/dir/f.bin" || call.entry != e.remote.entry {
		t.Fatalf("saved = %+v", call)
	}
	if call.dst != filepath.Join(out, "colA", "dir", "f.bin") {
		t.Fatalf("dst = %q, want %q", call.dst, filepath.Join(out, "colA", "dir", "f.bin"))
	}

	// Release is called exactly once after the job reaches a terminal state.
	deadline := time.Now().Add(2 * time.Second)
	for e.remote.releases.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := e.remote.releases.Load(); got != 1 {
		t.Fatalf("releases = %d, want 1", got)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/transfers", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list transfers status = %d", rec.Code)
	}
	var list transfersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Jobs) != 1 || list.Jobs[0].ID != tr.ID {
		t.Fatalf("jobs = %+v", list.Jobs)
	}

	rec = doJSON(t, h, http.MethodDelete, "/api/transfers/"+tr.ID, "", loop, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("cancel transfer status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestTransferResolveErrorMaps(t *testing.T) {
	e := newTestEnv("")
	e.remote.err = core.E(core.ErrNotFound, "entry not found")
	h := e.srv.Handler()

	payload, err := json.Marshal(transferRequest{URI: "p2pdrive://" + testNodeID, Path: "colA/x", Out: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, h, http.MethodPost, "/api/transfers", string(payload), "127.0.0.1:40015", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("resolve error status = %d, want 404 (body %s)", rec.Code, rec.Body.String())
	}
	var env errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Error.Code != core.ErrNotFound {
		t.Fatalf("error code = %q, want NOT_FOUND", env.Error.Code)
	}
}

func TestEventsSSE(t *testing.T) {
	e := newTestEnv("")
	ts := httptest.NewServer(e.srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}

	br := bufio.NewReader(resp.Body)
	// The initial comment frame proves the subscription is live.
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read initial ping: %v", err)
	}
	if !strings.HasPrefix(line, ":") {
		t.Fatalf("first line = %q, want comment", line)
	}
	if _, err := br.ReadString('\n'); err != nil {
		t.Fatalf("read blank line: %v", err)
	}

	e.hub.Publish(map[string]any{
		"type": "transfer.progress",
		"job":  map[string]any{"id": "j1", "state": "running"},
	})

	data := ""
	for i := 0; i < 10; i++ {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read event: %v", err)
		}
		if strings.HasPrefix(line, "data: ") {
			data = strings.TrimSpace(strings.TrimPrefix(line, "data: "))
			break
		}
	}
	if data == "" {
		t.Fatal("no data frame received")
	}
	var ev struct {
		Type string `json:"type"`
		Job  struct {
			ID string `json:"id"`
		} `json:"job"`
	}
	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		t.Fatalf("decode event %q: %v", data, err)
	}
	if ev.Type != "transfer.progress" || ev.Job.ID != "j1" {
		t.Fatalf("event = %+v", ev)
	}
	cancel()
}

func TestConsoleStaticHosting(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>console</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	const loop = "127.0.0.1:40016"

	s := New(Deps{ConsoleDir: dir})
	rec := doJSON(t, s.Handler(), http.MethodGet, "/", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("root ui status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "console") {
		t.Fatalf("root ui body = %q", rec.Body.String())
	}

	// Legacy /console/ redirects to the root UI.
	rec = doJSON(t, s.Handler(), http.MethodGet, "/console/", "", loop, nil)
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("legacy console status = %d, want 301", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Fatalf("legacy console location = %q, want /", loc)
	}

	// With a token, the root UI still loads (so the browser can show a login
	// form), while API calls remain protected.
	sTok := New(Deps{ConsoleDir: dir, Token: "abc"})
	rec = doJSON(t, sTok.Handler(), http.MethodGet, "/", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("root ui with token status = %d, want 200", rec.Code)
	}
	rec = doJSON(t, sTok.Handler(), http.MethodGet, "/api/node", "", loop, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("api without token status = %d, want 401", rec.Code)
	}
	// Legacy /console/ stays behind authMiddleware.
	rec = doJSON(t, sTok.Handler(), http.MethodGet, "/console/", "", loop, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy console without token status = %d, want 401", rec.Code)
	}
}

func TestTransfersSameEntryNameAcrossCollections(t *testing.T) {
	e := newTestEnv("")
	h := e.srv.Handler()
	const loop = "127.0.0.1:40017"
	out := t.TempDir()

	// 两个不同合集里存在同名文件 shared.bin，拉到同一输出目录时必须保留 <collection>/ 隔离，不能互相覆盖。
	for _, tc := range []struct {
		path string
		body string
	}{
		{"colA/shared.bin", "payload-A"},
		{"colB/shared.bin", "payload-B"},
	} {
		e.remote.entry = core.Entry{Path: "shared.bin", Sha: shaOf(tc.body), Size: int64(len(tc.body))}
		payload, err := json.Marshal(transferRequest{
			URI:  "p2pdrive://" + testNodeID + "?d=127.0.0.1%3A9",
			Path: tc.path,
			Out:  out,
		})
		if err != nil {
			t.Fatal(err)
		}
		rec := doJSON(t, h, http.MethodPost, "/api/transfers", string(payload), loop, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/transfers %s status=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
	}

	e.tm.mu.Lock()
	calls := append([]savedCall(nil), e.tm.saved...)
	e.tm.mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("saved calls = %d, want 2", len(calls))
	}
	wantA := filepath.Join(out, "colA", "shared.bin")
	wantB := filepath.Join(out, "colB", "shared.bin")
	if calls[0].dst != wantA || calls[1].dst != wantB {
		t.Fatalf("dsts = [%q, %q], want [%q, %q]", calls[0].dst, calls[1].dst, wantA, wantB)
	}
}

func TestNodeAndTokenMultiDirectInvite(t *testing.T) {
	wantAddrs := []string{"192.168.1.10:9000", "10.0.0.5:9000"}
	s := New(Deps{
		Key:  &fakeKey{id: testNodeID},
		Gate: &fakeGate{},
		NodeInfo: func() NodeStatus {
			return NodeStatus{
				Proto:       "quic",
				Signal:      "wss://signal.example/peerjs",
				DirectAddr:  wantAddrs[0],
				DirectAddrs: wantAddrs,
			}
		},
	})
	h := s.Handler()
	const loop = "127.0.0.1:40018"

	rec := doJSON(t, h, http.MethodGet, "/api/node", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/node status=%d body=%s", rec.Code, rec.Body.String())
	}
	var nr nodeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &nr); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(nr.DirectAddrs, wantAddrs) || nr.DirectAddr != wantAddrs[0] {
		t.Fatalf("node directAddrs=%v directAddr=%q, want %v", nr.DirectAddrs, nr.DirectAddr, wantAddrs)
	}
	u, err := url.Parse(nr.Invite)
	if err != nil {
		t.Fatalf("parse node invite %q: %v", nr.Invite, err)
	}
	if got := u.Query()["d"]; !reflect.DeepEqual(got, wantAddrs) {
		t.Fatalf("node invite d=%v, want %v (uri=%q)", got, wantAddrs, nr.Invite)
	}
	if got := u.Query().Get("p"); got != "quic" {
		t.Fatalf("node invite p=%q, want quic (uri=%q)", got, nr.Invite)
	}

	rec = doJSON(t, h, http.MethodPost, "/api/share/token", `{"scope":"colA","ttlSec":3600}`, loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/share/token status=%d body=%s", rec.Code, rec.Body.String())
	}
	var tr tokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}
	u2, err := url.Parse(tr.URI)
	if err != nil {
		t.Fatalf("parse token invite %q: %v", tr.URI, err)
	}
	if got := u2.Query()["d"]; !reflect.DeepEqual(got, wantAddrs) {
		t.Fatalf("token invite d=%v, want %v (uri=%q)", got, wantAddrs, tr.URI)
	}
	if got := u2.Query().Get("p"); got != "quic" {
		t.Fatalf("token invite p=%q, want quic (uri=%q)", got, tr.URI)
	}
}

// TestShareTokenValidationAndRevoke：scope 必填、ttl 必须有限、scope 经 ValidScope 校验；吊销路由 204。
func TestShareTokenValidationAndRevoke(t *testing.T) {
	lib := newFakeLib()
	if err := lib.PutCollection(core.Collection{Name: "colA", Entries: []core.Entry{}}); err != nil {
		t.Fatal(err)
	}
	rev := &fakeRevoker{}
	s := New(Deps{
		Key:         &fakeKey{id: testNodeID},
		Gate:        &fakeGate{},
		Lib:         lib,
		TokenRevoke: rev,
	})
	h := s.Handler()
	const loop = "127.0.0.1:40019"

	// scope 必填：缺省不再默认 all。
	for _, body := range []string{`{"ttlSec":3600}`, `{"scope":"  ","ttlSec":3600}`} {
		rec := doJSON(t, h, http.MethodPost, "/api/share/token", body, loop, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST token %s status=%d body=%s, want 400", body, rec.Code, rec.Body.String())
		}
	}
	// ttlSec 必须 > 0（不再签发永不过期 token）。
	for _, body := range []string{`{"scope":"colA","ttlSec":0}`, `{"scope":"colA","ttlSec":-1}`, `{"scope":"colA"}`} {
		rec := doJSON(t, h, http.MethodPost, "/api/share/token", body, loop, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST token %s status=%d body=%s, want 400", body, rec.Code, rec.Body.String())
		}
	}
	// 不存在的合集 → 404（ValidScope 校验）。
	rec := doJSON(t, h, http.MethodPost, "/api/share/token", `{"scope":"missing","ttlSec":3600}`, loop, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST token missing scope status=%d body=%s, want 404", rec.Code, rec.Body.String())
	}

	// 吊销：缺 token → 400；正常 → 204 并转交 revoker。
	rec = doJSON(t, h, http.MethodPost, "/api/share/token/revoke", `{}`, loop, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("revoke empty status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/share/token/revoke", `{"token":"tok.colA"}`, loop, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke status=%d body=%s, want 204", rec.Code, rec.Body.String())
	}
	rev.mu.Lock()
	defer rev.mu.Unlock()
	if len(rev.revoked) != 1 || rev.revoked[0] != "tok.colA" {
		t.Fatalf("revoked = %v", rev.revoked)
	}
}
