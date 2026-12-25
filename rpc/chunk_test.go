package rpc_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/rpc"
	"github.com/Hana-ame/peerdrive/transfer"
)

var _ transfer.ChunkSource = (*rpc.Client)(nil)

type fakeChunkStore struct {
	*fakeStore
	manifests map[core.Hash]core.FileManifest
	pageLimit int // 仅测试用：模拟对端小页，逼客户端走分页循环
}

func (s *fakeChunkStore) ManifestPage(fileSha core.Hash, after, limit int) (core.ChunkManifestResult, error) {
	m, ok := s.manifests[fileSha]
	if !ok {
		return core.ChunkManifestResult{}, core.E(core.ErrNotFound, "no manifest")
	}
	if after < 0 {
		return core.ChunkManifestResult{}, core.E(core.ErrBadRequest, "negative after")
	}
	if limit <= 0 {
		limit = core.ChunkManifestPageDefault
	}
	if s.pageLimit > 0 && limit > s.pageLimit {
		limit = s.pageLimit
	}
	if limit > core.ChunkManifestPageMax {
		limit = core.ChunkManifestPageMax
	}
	res := core.ChunkManifestResult{
		FileSha: m.FileSha, Size: m.Size, ChunkSize: m.ChunkSize,
		ChunkCount: m.ChunkCount, Chunks: []core.Chunk{}, Next: m.ChunkCount,
	}
	if after >= m.ChunkCount {
		return res, nil
	}
	end := after + limit
	if end > m.ChunkCount {
		end = m.ChunkCount
	}
	res.Chunks = append(res.Chunks, m.Chunks[after:end]...)
	res.Next = end
	return res, nil
}

func (s *fakeChunkStore) OpenChunk(fileSha core.Hash, idx int) (core.Chunk, io.ReadCloser, error) {
	m, ok := s.manifests[fileSha]
	if !ok {
		return core.Chunk{}, nil, core.E(core.ErrNotFound, "no manifest")
	}
	if idx < 0 || idx >= m.ChunkCount {
		return core.Chunk{}, nil, core.E(core.ErrNotFound, "no chunk")
	}
	c := m.Chunks[idx]
	data, ok := s.blobs[c.Sha]
	if !ok {
		return core.Chunk{}, nil, core.E(core.ErrNotFound, "no chunk data")
	}
	return c, io.NopCloser(bytes.NewReader(data)), nil
}

func newChunkRPCFixture() (*fixture, *fakeChunkStore, core.Hash, core.Hash) {
	// 5 个 chunk，测试分页（pageLimit=2）和跨 scope 探测。
	chunksData := [][]byte{
		[]byte("chunk-0"), []byte("chunk-1"), []byte("chunk-2"), []byte("chunk-3"), []byte("chunk-4"),
	}
	var data []byte
	chunks := make([]core.Chunk, len(chunksData))
	blobs := map[core.Hash][]byte{}
	var off int64
	for i, b := range chunksData {
		sha := shaOf(b)
		chunks[i] = core.Chunk{Index: i, Off: off, N: int64(len(b)), Sha: sha}
		blobs[sha] = b
		data = append(data, b...)
		off += int64(len(b))
	}
	fileSha := shaOf(data)
	manifest := core.FileManifest{
		FileSha: fileSha, Size: int64(len(data)), ChunkSize: core.ChunkSize,
		ChunkCount: len(chunks), Chunks: chunks,
	}
	// 另一 scope 的文件复用同一个 chunk sha，用来验证按 (fileSha, idx) 鉴权不跨 scope 泄漏。
	otherSha := shaOf([]byte("colB file"))
	otherManifest := core.FileManifest{
		FileSha: otherSha, Size: int64(len(chunksData[0])), ChunkSize: core.ChunkSize,
		ChunkCount: 1,
		Chunks:     []core.Chunk{{Index: 0, Off: 0, N: int64(len(chunksData[0])), Sha: chunks[0].Sha}},
	}

	base := &fakeStore{
		blobs:   blobs,
		statErr: map[core.Hash]error{},
		openErr: map[core.Hash]error{},
		short:   map[core.Hash]int{},
	}
	cs := &fakeChunkStore{
		fakeStore: base,
		manifests: map[core.Hash]core.FileManifest{fileSha: manifest, otherSha: otherManifest},
		pageLimit: 2,
	}
	snapA := core.ShareSnapshot{
		Version: "aaaaaaaaaaaaaaaa",
		Collections: []core.Collection{{Name: "colA", Entries: []core.Entry{
			{Path: "file.bin", Sha: fileSha, Size: int64(len(data))},
		}}},
	}
	snapB := core.ShareSnapshot{
		Version: "bbbbbbbbbbbbbbbb",
		Collections: []core.Collection{{Name: "colB", Entries: []core.Entry{
			{Path: "other.bin", Sha: otherSha, Size: otherManifest.Size},
		}}},
	}
	gate := &fakeGate{tokens: map[string]fakeToken{
		"tokA": {scope: "colA"},
		"tokB": {scope: "colB"},
	}}
	lib := &fakeLib{snapshots: map[string]core.ShareSnapshot{"colA": snapA, "colB": snapB}}
	srv := rpc.NewServer(rpc.Deps{
		NodeID: "0123456789abcdef0123456789abcdef",
		Proto:  "classic",
		Store:  cs,
		Lib:    lib,
		Gate:   gate,
	})
	fx := &fixture{gate: gate, lib: lib, store: base, srv: srv}
	return fx, cs, fileSha, otherSha
}

func TestChunkRPCAndScopeChecks(t *testing.T) {
	fx, cs, fileSha, otherSha := newChunkRPCFixture()
	cs.pageLimit = 2
	const meta = "p2pd/1;proto=classic;auth=abcd"
	csess, _, stop := startPair(t, fx, meta)
	defer func() { _ = stop() }()

	ctx := context.Background()
	cl, err := rpc.Dial(ctx, csess, rpc.ClientOptions{Token: "tokA"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()

	if !cl.HasCap(core.ChunkCaps) {
		t.Fatalf("caps = %v, want %s", cl.Node().Caps, core.ChunkCaps)
	}
	if len(cl.Node().Caps) != 4 || cl.Node().Caps[2] != core.ChunkCaps || cl.Node().Caps[3] != core.SharePageCaps {
		t.Fatalf("caps = %v, want [sha256 range chunk.v1 share.page.v1]", cl.Node().Caps)
	}

	p, err := cl.ChunkManifest(ctx, fileSha, 2, 2)
	if err != nil {
		t.Fatalf("ChunkManifest: %v", err)
	}
	if len(p.Chunks) != 2 || p.Chunks[0].Index != 2 || p.Chunks[1].Index != 3 || p.Next != 4 || p.ChunkCount != 5 {
		t.Fatalf("ChunkManifest page = %+v", p)
	}

	m, err := cl.FetchManifest(ctx, fileSha)
	if err != nil {
		t.Fatalf("FetchManifest: %v", err)
	}
	if m.FileSha != fileSha || m.ChunkCount != 5 || len(m.Chunks) != 5 {
		t.Fatalf("FetchManifest = %+v", m)
	}
	for i, c := range m.Chunks {
		if c.Index != i {
			t.Fatalf("manifest chunk %d = %+v", i, c)
		}
		rc, err := cl.OpenChunk(ctx, fileSha, i)
		if err != nil {
			t.Fatalf("OpenChunk(%d): %v", i, err)
		}
		got, rerr := io.ReadAll(rc)
		cerr := rc.Close()
		if rerr != nil || cerr != nil || !bytes.Equal(got, cs.blobs[c.Sha]) {
			t.Fatalf("OpenChunk(%d) got %q rerr=%v cerr=%v", i, got, rerr, cerr)
		}
	}

	// scope 之外的文件、越界 chunk 都返回 NOT_FOUND。
	if _, err := cl.FetchManifest(ctx, otherSha); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("FetchManifest(other scope) err = %v, want NOT_FOUND", err)
	}
	if _, err := cl.OpenChunk(ctx, otherSha, 0); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("OpenChunk(other scope) err = %v, want NOT_FOUND", err)
	}
	if _, err := cl.OpenChunk(ctx, fileSha, 5); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("OpenChunk(out of range) err = %v, want NOT_FOUND", err)
	}

	// colB token 只能看到自己的 fileSha，即使 chunk sha 与 colA 文件相同。
	csessB, _, stopB := startPair(t, fx, meta)
	defer func() { _ = stopB() }()
	clB, err := rpc.Dial(ctx, csessB, rpc.ClientOptions{Token: "tokB"})
	if err != nil {
		t.Fatalf("Dial tokB: %v", err)
	}
	defer clB.Close()
	mB, err := clB.FetchManifest(ctx, otherSha)
	if err != nil || mB.ChunkCount != 1 {
		t.Fatalf("FetchManifest colB = %+v, %v", mB, err)
	}
	rc, err := clB.OpenChunk(ctx, otherSha, 0)
	if err != nil {
		t.Fatalf("OpenChunk colB: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, []byte("chunk-0")) {
		t.Fatalf("OpenChunk colB got %q", got)
	}
	if _, err := clB.FetchManifest(ctx, fileSha); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("colB FetchManifest(colA) err = %v, want NOT_FOUND", err)
	}
}

func TestOldNodeWithoutChunkCapStaysCompatible(t *testing.T) {
	fx := newFixture()
	csess, _, stop := startPair(t, fx, "p2pd/1;proto=classic;auth=abcd")
	defer func() { _ = stop() }()
	ctx := context.Background()
	cl, err := rpc.Dial(ctx, csess, rpc.ClientOptions{Token: "tokA"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()
	if cl.HasCap(core.ChunkCaps) {
		t.Fatalf("old node caps = %v, must not include chunk cap", cl.Node().Caps)
	}
	if len(cl.Node().Caps) != 3 || cl.Node().Caps[0] != "sha256" || cl.Node().Caps[1] != "range" || cl.Node().Caps[2] != core.SharePageCaps {
		t.Fatalf("old node caps = %v, want [sha256 range %s]", cl.Node().Caps, core.SharePageCaps)
	}
	if _, err := cl.FetchManifest(ctx, fx.shaData); core.CodeOf(err) != core.ErrUnsupported {
		t.Fatalf("FetchManifest on old node err = %v, want UNSUPPORTED", err)
	}
	if _, err := cl.OpenChunk(ctx, fx.shaData, 0); core.CodeOf(err) != core.ErrUnsupported {
		t.Fatalf("OpenChunk on old node err = %v, want UNSUPPORTED", err)
	}
}
