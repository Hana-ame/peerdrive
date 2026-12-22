package blob_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Hana-ame/peerdrive/blob"
	"github.com/Hana-ame/peerdrive/core"
)

func TestPutMultiChunkManifestRangeAndSegments(t *testing.T) {
	s, root := openTestStore(t)
	data := pattern(2*core.ChunkSize+12345, 21)
	data[core.ChunkSize+5] ^= 0xff // pattern 周期 256，1 MiB 对齐会撞块；改一字节确保 3 块内容各异
	sha, n, err := s.PutNamed(bytes.NewReader(data), "big.bin")
	if err != nil {
		t.Fatalf("PutNamed: %v", err)
	}
	if sha != hashOf(data) || n != int64(len(data)) {
		t.Fatalf("PutNamed = (%s,%d)", sha, n)
	}
	if got := countFiles(t, filepath.Join(root, "blobs")); got != 3 {
		t.Fatalf("blobs files = %d, want 3 chunks", got)
	}
	info, err := s.Stat(sha)
	if err != nil || info.Size != int64(len(data)) || info.Name != "big.bin" {
		t.Fatalf("Stat = %+v, %v", info, err)
	}
	m, err := s.Manifest(sha)
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if m.FileSha != sha || m.Size != int64(len(data)) || m.ChunkSize != core.ChunkSize || m.ChunkCount != 3 || len(m.Chunks) != 3 {
		t.Fatalf("manifest header = %+v", m)
	}
	wantLens := []int64{core.ChunkSize, core.ChunkSize, 12345}
	var off int64
	for i, c := range m.Chunks {
		if c.Index != i || c.Off != off || c.N != wantLens[i] {
			t.Fatalf("chunk %d = %+v, want off=%d n=%d", i, c, off, wantLens[i])
		}
		if c.Sha != hashOf(data[c.Off:c.Off+c.N]) {
			t.Fatalf("chunk %d sha mismatch", i)
		}
		off += c.N
		_, rc, cerr := s.OpenChunk(sha, i)
		if cerr != nil {
			t.Fatalf("OpenChunk(%d): %v", i, cerr)
		}
		got, rerr := io.ReadAll(rc)
		_ = rc.Close()
		if rerr != nil || !bytes.Equal(got, data[int(c.Off):int(c.Off+c.N)]) {
			t.Fatalf("OpenChunk(%d) content mismatch rerr=%v", i, rerr)
		}
	}
	if off != int64(len(data)) {
		t.Fatalf("chunk total = %d, want %d", off, len(data))
	}
	if _, rc, err := s.OpenChunk(sha, 3); core.CodeOf(err) != core.ErrNotFound {
		if rc != nil {
			_ = rc.Close()
		}
		t.Fatalf("OpenChunk(3) err = %v, want NOT_FOUND", err)
	}

	// 跨块 range 透明拼装（blob.open 的兼容路径）。
	start := int64(core.ChunkSize - 10)
	length := int64(30)
	rc, err := s.Open(sha, start, length)
	if err != nil {
		t.Fatalf("Open cross chunk: %v", err)
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || !bytes.Equal(got, data[start:start+length]) {
		t.Fatalf("cross chunk range mismatch: len=%d err=%v", len(got), rerr)
	}
	rc, err = s.Open(sha, 0, 0)
	if err != nil {
		t.Fatalf("Open full: %v", err)
	}
	got, _ = io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, data) {
		t.Fatalf("full open mismatch len=%d", len(got))
	}

	// manifest 分页。
	p1, err := s.ManifestPage(sha, 0, 2)
	if err != nil || len(p1.Chunks) != 2 || p1.Next != 2 || p1.ChunkCount != 3 {
		t.Fatalf("ManifestPage(0,2) = %+v, %v", p1, err)
	}
	p2, err := s.ManifestPage(sha, p1.Next, 2)
	if err != nil || len(p2.Chunks) != 1 || p2.Chunks[0].Index != 2 || p2.Next != 3 {
		t.Fatalf("ManifestPage(2,2) = %+v, %v", p2, err)
	}
	p3, err := s.ManifestPage(sha, 3, 10)
	if err != nil || len(p3.Chunks) != 0 || p3.Next != 3 {
		t.Fatalf("ManifestPage(3) = %+v, %v", p3, err)
	}

	// 按 chunk sha 反查片段。
	segs, err := s.Segments(m.Chunks[1].Sha)
	if err != nil || len(segs) != 1 {
		t.Fatalf("Segments = %+v, %v", segs, err)
	}
	if segs[0].FileSha != sha || segs[0].Index != 1 || segs[0].Off != m.Chunks[1].Off || segs[0].N != m.Chunks[1].N {
		t.Fatalf("segment = %+v", segs[0])
	}
}

func TestPutRefMultiChunkZeroCopyAndDrift(t *testing.T) {
	s, root := openTestStore(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "movie.bin")
	data := pattern(2*core.ChunkSize+777, 31)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	baseTime := time.Unix(1700000000, 0)
	if err := os.Chtimes(p, baseTime, baseTime); err != nil {
		t.Fatal(err)
	}
	sha, n, err := s.PutRef(p, "movie.bin")
	if err != nil || sha != hashOf(data) || n != int64(len(data)) {
		t.Fatalf("PutRef = (%s,%d,%v)", sha, n, err)
	}
	if got := countFiles(t, filepath.Join(root, "blobs")); got != 0 {
		t.Fatalf("blobs files = %d, want 0", got)
	}
	m, err := s.Manifest(sha)
	if err != nil || m.ChunkCount != 3 {
		t.Fatalf("Manifest = %+v, %v", m, err)
	}
	for i, c := range m.Chunks {
		_, rc, err := s.OpenChunk(sha, i)
		if err != nil {
			t.Fatalf("OpenChunk(%d): %v", i, err)
		}
		got, _ := io.ReadAll(rc)
		_ = rc.Close()
		if !bytes.Equal(got, data[c.Off:c.Off+c.N]) {
			t.Fatalf("ref OpenChunk(%d) mismatch", i)
		}
	}

	// 原地修改同大小但 mtime 变化：所有访问入口都必须 NOT_FOUND，不能回退成 manifest 可访问。
	mod := append([]byte(nil), data...)
	mod[core.ChunkSize+5] ^= 0xff
	if err := os.WriteFile(p, mod, 0o600); err != nil {
		t.Fatal(err)
	}
	later := baseTime.Add(10 * time.Second)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Manifest(sha); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("Manifest after drift err = %v, want NOT_FOUND", err)
	}
	if _, err := s.ManifestPage(sha, 0, 0); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("ManifestPage after drift err = %v, want NOT_FOUND", err)
	}
	if _, rc, err := s.OpenChunk(sha, 0); core.CodeOf(err) != core.ErrNotFound {
		if rc != nil {
			_ = rc.Close()
		}
		t.Fatalf("OpenChunk after drift err = %v, want NOT_FOUND", err)
	}
	assertBlobGone(t, s, sha)
}

func TestEmptyFileManifestAndChunks(t *testing.T) {
	s, _ := openTestStore(t)
	sha, n, err := s.Put(bytes.NewReader(nil))
	if err != nil || sha != hashOf(nil) || n != 0 {
		t.Fatalf("Put empty = (%s,%d,%v)", sha, n, err)
	}
	m, err := s.Manifest(sha)
	if err != nil || m.ChunkCount != 0 || len(m.Chunks) != 0 || m.Size != 0 {
		t.Fatalf("empty manifest = %+v, %v", m, err)
	}
	page, err := s.ManifestPage(sha, 0, 0)
	if err != nil || page.ChunkCount != 0 || len(page.Chunks) != 0 || page.Next != 0 {
		t.Fatalf("empty page = %+v, %v", page, err)
	}
	if _, _, err := s.OpenChunk(sha, 0); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("empty OpenChunk err = %v, want NOT_FOUND", err)
	}
	rc, err := s.Open(sha, 0, 0)
	if err != nil {
		t.Fatalf("Open empty: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if len(got) != 0 {
		t.Fatalf("empty Open got %d bytes", len(got))
	}

	// 空外部文件同样零 chunk。
	p := filepath.Join(t.TempDir(), "empty.bin")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	refSha, refN, err := s.PutRef(p, "empty.bin")
	if err != nil || refSha != sha || refN != 0 {
		t.Fatalf("PutRef empty = (%s,%d,%v)", refSha, refN, err)
	}
	m2, err := s.Manifest(refSha)
	if err != nil || m2.ChunkCount != 0 {
		t.Fatalf("empty ref manifest = %+v, %v", m2, err)
	}
}

func TestManifestChunkSizesAndHash(t *testing.T) {
	s, _ := openTestStore(t)
	data := pattern(core.ChunkSize+1, 41)
	sha, _, err := s.Put(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Manifest(sha)
	if err != nil || m.ChunkCount != 2 {
		t.Fatalf("Manifest = %+v, %v", m, err)
	}
	if m.Chunks[0].N != core.ChunkSize || m.Chunks[1].N != 1 {
		t.Fatalf("chunk sizes = %d,%d", m.Chunks[0].N, m.Chunks[1].N)
	}
	sum := sha256.Sum256(data[core.ChunkSize:])
	if m.Chunks[1].Sha != core.Hash(hex.EncodeToString(sum[:])) {
		t.Fatalf("last chunk sha mismatch")
	}
	// 按 (file_sha, idx) 读，不能按裸 chunk_sha 查。
	if _, err := s.Segments(core.Hash("not-a-sha")); core.CodeOf(err) != core.ErrBadRequest {
		t.Fatalf("Segments invalid sha err = %v, want BAD_REQUEST", err)
	}
	var _ *blob.Store = s
}
