package transfer_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/transfer"
)

type fakeChunkSource struct {
	mu        sync.Mutex
	data      map[core.Hash][]byte
	manifest  core.FileManifest
	calls     map[int]int
	failTimes map[int]int
	failErr   map[int]error
	badHash   map[int]bool
	extra     map[int]int
	truncate  map[int]bool
	infinite  map[int]bool
}

func newFakeChunkSource(data []byte, chunkData [][]byte) (*fakeChunkSource, core.FileManifest) {
	m := core.FileManifest{
		FileSha: shaOf(data), Size: int64(len(data)), ChunkSize: int64(len(chunkData[0])),
		ChunkCount: len(chunkData), Chunks: make([]core.Chunk, len(chunkData)),
	}
	bySha := map[core.Hash][]byte{}
	var off int64
	for i, b := range chunkData {
		sha := shaOf(b)
		m.Chunks[i] = core.Chunk{Index: i, Off: off, N: int64(len(b)), Sha: sha}
		bySha[sha] = b
		off += int64(len(b))
	}
	return &fakeChunkSource{
		data: bySha, manifest: m, calls: map[int]int{},
		failTimes: map[int]int{}, failErr: map[int]error{},
		badHash: map[int]bool{}, extra: map[int]int{},
		truncate: map[int]bool{}, infinite: map[int]bool{},
	}, m
}

func (s *fakeChunkSource) OpenChunk(ctx context.Context, fileSha core.Hash, idx int) (io.ReadCloser, error) {
	s.mu.Lock()
	s.calls[idx]++
	if n := s.failTimes[idx]; n > 0 {
		s.failTimes[idx] = n - 1
		err := s.failErr[idx]
		s.mu.Unlock()
		return nil, err
	}
	badHash := s.badHash[idx]
	extra := s.extra[idx]
	trunc := s.truncate[idx]
	inf := s.infinite[idx]
	s.mu.Unlock()

	if inf {
		return io.NopCloser(&infiniteReader{ctx: ctx, b: []byte("x")}), nil
	}
	m := s.manifest
	if idx < 0 || idx >= m.ChunkCount {
		return nil, core.E(core.ErrNotFound, "no chunk")
	}
	ch := m.Chunks[idx]
	b, ok := s.data[ch.Sha]
	if !ok {
		return nil, core.E(core.ErrNotFound, "no data")
	}
	b = append([]byte(nil), b...)
	if badHash {
		b[0] ^= 0xff
	}
	if trunc && len(b) > 0 {
		b = b[:len(b)-1]
	}
	for i := 0; i < extra; i++ {
		b = append(b, 'z')
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (s *fakeChunkSource) callCount(idx int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[idx]
}

type infiniteReader struct {
	ctx context.Context
	b   []byte
}

func (r *infiniteReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

func (r *infiniteReader) Close() error { return nil }

func makeChunkedData(n int) ([]byte, [][]byte) {
	data := pattern(n)
	// 3 块：4 + 4 + 剩余；n 应 >= 9。
	return data, [][]byte{data[:4], data[4:8], data[8:]}
}

func TestChunkFetcherResumesFromBitmapAndSkipsCompletedChunks(t *testing.T) {
	data, parts := makeChunkedData(11)
	src, m := newFakeChunkSource(data, parts)
	// 第一轮：chunk 2 返回不可重试 NOT_FOUND，前两块已成功落位图。
	src.failTimes[2] = 100
	src.failErr[2] = core.E(core.ErrNotFound, "gone")
	dst := filepath.Join(t.TempDir(), "out", "file.bin")
	var finalDone, finalTotal int64
	fetcher := &transfer.ChunkFetcher{Source: src}
	err := fetcher.Fetch(context.Background(), transfer.ChunkTask{
		Dst: dst, Manifest: m, Concurrency: 1, MaxAttempts: 3, RetryDelay: time.Millisecond,
		OnProgress: func(done, total int64) { finalDone, finalTotal = done, total },
	})
	if core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("first Fetch err = %v, want NOT_FOUND", err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dst exists after failed fetch: %v", err)
	}
	if _, err := os.Stat(dst + ".part"); err != nil {
		t.Fatalf("part missing after failed fetch: %v", err)
	}
	stData, err := os.ReadFile(dst + ".part.state")
	if err != nil || len(stData) == 0 {
		t.Fatalf("state missing after failed fetch: %v", err)
	}
	if src.callCount(0) != 1 || src.callCount(1) != 1 || src.callCount(2) != 1 {
		t.Fatalf("first round calls = %d,%d,%d", src.callCount(0), src.callCount(1), src.callCount(2))
	}

	// 第二轮：清除失败，断点续传应只重拉 chunk 2。
	src.mu.Lock()
	src.failTimes[2] = 0
	src.mu.Unlock()
	err = fetcher.Fetch(context.Background(), transfer.ChunkTask{
		Dst: dst, Manifest: m, Concurrency: 1, MaxAttempts: 3, RetryDelay: time.Millisecond,
		OnProgress: func(done, total int64) { finalDone, finalTotal = done, total },
	})
	if err != nil {
		t.Fatalf("second Fetch: %v", err)
	}
	if src.callCount(0) != 1 || src.callCount(1) != 1 || src.callCount(2) != 2 {
		t.Fatalf("second round calls = %d,%d,%d, want 1,1,2", src.callCount(0), src.callCount(1), src.callCount(2))
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("dst mismatch err=%v", err)
	}
	if finalDone != int64(len(data)) || finalTotal != int64(len(data)) {
		t.Fatalf("progress = %d/%d, want %d", finalDone, finalTotal, len(data))
	}
	for _, suffix := range []string{".part", ".part.state"} {
		if _, err := os.Stat(dst + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("leftover %s: %v", suffix, err)
		}
	}
}

func TestChunkFetcherMissingStateIgnoresPartSize(t *testing.T) {
	data, parts := makeChunkedData(11)
	src, m := newFakeChunkSource(data, parts)
	dir := t.TempDir()
	dst := filepath.Join(dir, "file.bin")
	// 预置一个大小==size 但内容全错的 .part，且没有 .part.state。
	if err := os.WriteFile(dst+".part", bytes.Repeat([]byte("X"), len(data)), 0o644); err != nil {
		t.Fatal(err)
	}
	fetcher := &transfer.ChunkFetcher{Source: src}
	if err := fetcher.Fetch(context.Background(), transfer.ChunkTask{
		Dst: dst, Manifest: m, Concurrency: 2, MaxAttempts: 2, RetryDelay: time.Millisecond,
	}); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	for i := 0; i < len(parts); i++ {
		if src.callCount(i) != 1 {
			t.Fatalf("chunk %d calls = %d, want 1 (must not trust part size)", i, src.callCount(i))
		}
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, data) {
		t.Fatal("dst mismatch")
	}
}

func TestChunkFetcherRetryClassificationAndOversizeGuard(t *testing.T) {
	// 可重试错误（INTERNAL）重试到成功。
	data, parts := makeChunkedData(11)
	src, m := newFakeChunkSource(data, parts)
	src.failTimes[0] = 2
	src.failErr[0] = core.E(core.ErrInternal, "temporary")
	dst := filepath.Join(t.TempDir(), "retry.bin")
	fetcher := &transfer.ChunkFetcher{Source: src}
	if err := fetcher.Fetch(context.Background(), transfer.ChunkTask{
		Dst: dst, Manifest: m, Concurrency: 1, MaxAttempts: 3, RetryDelay: time.Millisecond,
	}); err != nil {
		t.Fatalf("retry Fetch: %v", err)
	}
	if src.callCount(0) != 3 {
		t.Fatalf("chunk 0 calls = %d, want 3", src.callCount(0))
	}

	// NOT_FOUND 不可重试：只调一次。
	src2, m2 := newFakeChunkSource(data, parts)
	src2.failTimes[0] = 100
	src2.failErr[0] = core.E(core.ErrNotFound, "nope")
	err := (&transfer.ChunkFetcher{Source: src2}).Fetch(context.Background(), transfer.ChunkTask{
		Dst: filepath.Join(t.TempDir(), "nf.bin"), Manifest: m2, Concurrency: 1, MaxAttempts: 5, RetryDelay: time.Millisecond,
	})
	if core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("notfound Fetch err = %v", err)
	}
	if src2.callCount(0) != 1 {
		t.Fatalf("NOT_FOUND calls = %d, want 1", src2.callCount(0))
	}

	// 哈希不匹配：重试到上限后失败，不可无限循环。
	src3, m3 := newFakeChunkSource(data, parts)
	src3.badHash[0] = true
	err = (&transfer.ChunkFetcher{Source: src3}).Fetch(context.Background(), transfer.ChunkTask{
		Dst: filepath.Join(t.TempDir(), "hash.bin"), Manifest: m3, Concurrency: 1, MaxAttempts: 2, RetryDelay: time.Millisecond,
	})
	if err == nil || core.CodeOf(err) != core.ErrInternal {
		t.Fatalf("bad hash Fetch err = %v, want INTERNAL", err)
	}
	if src3.callCount(0) != 2 {
		t.Fatalf("bad hash calls = %d, want 2", src3.callCount(0))
	}

	// 超长流：LimitReader 卡在 N+1，不会无限读；长度不符判错。
	src4, m4 := newFakeChunkSource(data, parts)
	src4.infinite[0] = true
	err = (&transfer.ChunkFetcher{Source: src4}).Fetch(context.Background(), transfer.ChunkTask{
		Dst: filepath.Join(t.TempDir(), "inf.bin"), Manifest: m4, Concurrency: 1, MaxAttempts: 1, RetryDelay: time.Millisecond,
	})
	if err == nil {
		t.Fatal("infinite stream accepted")
	}
	if src4.callCount(0) != 1 {
		t.Fatalf("infinite calls = %d, want 1", src4.callCount(0))
	}
}

func TestChunkFetcherEmptyFileExplicitBranch(t *testing.T) {
	empty := []byte{}
	// 构造合法的空 manifest（无 chunk，不应调用 Source）。
	m := core.FileManifest{FileSha: shaOf(empty), Size: 0, ChunkSize: core.ChunkSize, ChunkCount: 0, Chunks: []core.Chunk{}}
	dst := filepath.Join(t.TempDir(), "empty.bin")
	if err := os.WriteFile(dst+".part", []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst+".part.state", []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	called := false
	fetcher := &transfer.ChunkFetcher{Source: failingChunkSource{}}
	if err := fetcher.Fetch(context.Background(), transfer.ChunkTask{
		Dst: dst, Manifest: m,
		OnProgress: func(done, total int64) {
			called = true
			if done != 0 || total != 0 {
				t.Fatalf("empty progress = %d/%d", done, total)
			}
		},
	}); err != nil {
		t.Fatalf("empty Fetch: %v", err)
	}
	if !called {
		t.Fatal("empty progress not reported")
	}
	got, err := os.ReadFile(dst)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty dst len=%d err=%v", len(got), err)
	}
	for _, suffix := range []string{".part", ".part.state"} {
		if _, err := os.Stat(dst + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("leftover %s: %v", suffix, err)
		}
	}
}

type failingChunkSource struct{}

func (failingChunkSource) OpenChunk(context.Context, core.Hash, int) (io.ReadCloser, error) {
	return nil, core.E(core.ErrInternal, "should not be called for empty file")
}

func TestChunkFetcherWholeFileHashMismatchCleansPart(t *testing.T) {
	data, parts := makeChunkedData(11)
	src, m := newFakeChunkSource(data, parts)
	m.FileSha = shaOf([]byte("wrong whole file"))
	dst := filepath.Join(t.TempDir(), "bad.bin")
	fetcher := &transfer.ChunkFetcher{Source: src}
	err := fetcher.Fetch(context.Background(), transfer.ChunkTask{
		Dst: dst, Manifest: m, Concurrency: 2, MaxAttempts: 1, RetryDelay: time.Millisecond,
	})
	if err == nil {
		t.Fatal("whole file hash mismatch accepted")
	}
	for _, suffix := range []string{"", ".part", ".part.state"} {
		if _, serr := os.Stat(dst + suffix); !errors.Is(serr, os.ErrNotExist) {
			t.Fatalf("leftover %q after hash mismatch: %v", suffix, serr)
		}
	}
}

func TestChunkFetcherManifestValidation(t *testing.T) {
	data, parts := makeChunkedData(11)
	src, m := newFakeChunkSource(data, parts)
	fetcher := &transfer.ChunkFetcher{Source: src}
	bad := m
	bad.Chunks = append([]core.Chunk(nil), m.Chunks[:2]...)
	if err := fetcher.Fetch(context.Background(), transfer.ChunkTask{Dst: filepath.Join(t.TempDir(), "x"), Manifest: bad}); core.CodeOf(err) != core.ErrBadRequest {
		t.Fatalf("bad manifest err = %v, want BAD_REQUEST", err)
	}
	if err := (&transfer.ChunkFetcher{}).Fetch(context.Background(), transfer.ChunkTask{Dst: filepath.Join(t.TempDir(), "x"), Manifest: m}); core.CodeOf(err) != core.ErrInternal {
		t.Fatalf("nil source err = %v, want INTERNAL", err)
	}
	if err := fetcher.Fetch(context.Background(), transfer.ChunkTask{Manifest: m}); core.CodeOf(err) != core.ErrBadRequest {
		t.Fatalf("empty dst err = %v, want BAD_REQUEST", err)
	}
}
