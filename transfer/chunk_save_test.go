package transfer_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/transfer"
)

type fakeChunkProvider struct {
	*fakeChunkSource
	mu          sync.Mutex
	manifestErr error
	fetches     int
}

func (p *fakeChunkProvider) FetchManifest(_ context.Context, fileSha core.Hash) (core.FileManifest, error) {
	p.mu.Lock()
	p.fetches++
	err := p.manifestErr
	p.mu.Unlock()
	if err != nil {
		return core.FileManifest{}, err
	}
	if p.manifest.FileSha != fileSha {
		return core.FileManifest{}, core.E(core.ErrNotFound, "unknown file")
	}
	return p.manifest, nil
}

func TestManagerUsesChunkProviderWhenAvailable(t *testing.T) {
	data, parts := makeChunkedData(11)
	entry := core.Entry{Path: "movie.bin", Sha: shaOf(data), Size: int64(len(data))}
	src, manifest := newFakeChunkSource(data, parts)
	provider := &fakeChunkProvider{fakeChunkSource: src}
	if manifest.FileSha != entry.Sha {
		t.Fatalf("manifest sha mismatch")
	}
	fallback := &memSource{name: "fallback", data: data}
	dst := filepath.Join(t.TempDir(), "out.bin")
	tm := transfer.NewManager(transfer.Options{
		Sources:        []transfer.Source{fallback},
		ChunkProviders: []transfer.ChunkProvider{provider},
	})
	id, err := tm.Save(context.Background(), "media/movie.bin", entry, dst)
	if err != nil {
		t.Fatal(err)
	}
	job, err := tm.Wait(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != transfer.StateDone || job.Done != entry.Size || job.Err != "" {
		t.Fatalf("job = %+v", job)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(data) {
		t.Fatalf("dst bytes mismatch")
	}
	if len(fallback.offsets()) != 0 {
		t.Fatalf("fallback source should not be opened when chunk path succeeds: %v", fallback.offsets())
	}
	if provider.fetches != 1 {
		t.Fatalf("manifest fetches = %d, want 1", provider.fetches)
	}
	if _, err := os.Stat(dst + ".part.state"); !os.IsNotExist(err) {
		t.Fatalf(".part.state should be removed after success (err=%v)", err)
	}
}

func TestManagerFallsBackWhenChunkUnsupported(t *testing.T) {
	data, parts := makeChunkedData(11)
	entry := core.Entry{Path: "movie.bin", Sha: shaOf(data), Size: int64(len(data))}
	src, _ := newFakeChunkSource(data, parts)
	provider := &fakeChunkProvider{fakeChunkSource: src, manifestErr: core.E(core.ErrUnsupported, "chunk.v1 not supported")}
	fallback := &memSource{name: "fallback", data: data}
	dst := filepath.Join(t.TempDir(), "out.bin")
	tm := transfer.NewManager(transfer.Options{
		Sources:        []transfer.Source{fallback},
		ChunkProviders: []transfer.ChunkProvider{provider},
	})
	id, err := tm.Save(context.Background(), "media/movie.bin", entry, dst)
	if err != nil {
		t.Fatal(err)
	}
	job, err := tm.Wait(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != transfer.StateDone {
		t.Fatalf("job state = %s err=%s", job.State, job.Err)
	}
	if len(fallback.offsets()) == 0 {
		t.Fatalf("fallback source should be used for old peer")
	}
	if len(src.calls) != 0 {
		t.Fatalf("chunk source should not be opened after manifest unsupported: %v", src.calls)
	}
}

func TestManagerChunkProviderMismatchedManifestFallsBack(t *testing.T) {
	data, parts := makeChunkedData(11)
	entry := core.Entry{Path: "movie.bin", Sha: shaOf(data), Size: int64(len(data))}
	src, _ := newFakeChunkSource(data, parts)
	provider := &fakeChunkProvider{fakeChunkSource: src}
	// 伪造一个 Size 不匹配的 manifest，Manager 应拒绝分块并回退普通 Source。
	src.manifest.Size = entry.Size + 1
	fallback := &memSource{name: "fallback", data: data}
	dst := filepath.Join(t.TempDir(), "out.bin")
	tm := transfer.NewManager(transfer.Options{
		Sources:        []transfer.Source{fallback},
		ChunkProviders: []transfer.ChunkProvider{provider},
	})
	id, err := tm.Save(context.Background(), "media/movie.bin", entry, dst)
	if err != nil {
		t.Fatal(err)
	}
	job, err := tm.Wait(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != transfer.StateDone {
		t.Fatalf("job state = %s err=%s", job.State, job.Err)
	}
	if len(fallback.offsets()) == 0 {
		t.Fatalf("fallback source should be used for mismatched manifest")
	}
}
