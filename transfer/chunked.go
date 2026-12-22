package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// ChunkSource 是分块下载的取数源（rpc.Client.OpenChunk 满足）。
type ChunkSource interface {
	OpenChunk(ctx context.Context, fileSha core.Hash, idx int) (io.ReadCloser, error)
}

// ChunkProvider 是完整的分块取数端：既能分页取 manifest，也能按索引取 chunk。
// rpc.Client 与 cmd/p2pdrive 的 peerRegistry 都满足；Manager 用它在支持 chunk.v1
// 的对端上优先走分块路径，旧对端（UNSUPPORTED）自动回退普通 Source。
type ChunkProvider interface {
	ChunkSource
	FetchManifest(ctx context.Context, fileSha core.Hash) (core.FileManifest, error)
}

// ChunkTask 描述一次分块下载：目标路径 + 完整 FileManifest。
type ChunkTask struct {
	Dst         string
	Manifest    core.FileManifest
	Concurrency int
	MaxAttempts int
	Buffer      int
	RetryDelay  time.Duration
	OnProgress  func(done, total int64)
}

// ChunkFetcher 按 FileManifest 并发拉取 chunk，支持 .part + .part.state 位图续传。
type ChunkFetcher struct {
	Source ChunkSource
}

// partState 是 .part.state 的持久化格式：bitmap 记录哪些 chunk 已通过校验并写入 .part。
type partState struct {
	FileSha    string `json:"fileSha"`
	Size       int64  `json:"size"`
	ChunkSize  int64  `json:"chunkSize"`
	ChunkCount int    `json:"chunkCount"`
	Bitmap     []byte `json:"bitmap"`
}

func newPartState(m core.FileManifest) partState {
	return partState{
		FileSha:    string(m.FileSha),
		Size:       m.Size,
		ChunkSize:  m.ChunkSize,
		ChunkCount: m.ChunkCount,
		Bitmap:     make([]byte, bitmapLen(m.ChunkCount)),
	}
}

func bitmapLen(n int) int {
	if n <= 0 {
		return 0
	}
	return (n + 7) / 8
}

func bitSet(b []byte, idx int) bool {
	if idx < 0 || idx/8 >= len(b) {
		return false
	}
	return b[idx/8]&(1<<uint(idx%8)) != 0
}

func setBit(b []byte, idx int) {
	if idx < 0 || idx/8 >= len(b) {
		return
	}
	b[idx/8] |= 1 << uint(idx%8)
}

func bitmapDone(b []byte, chunks []core.Chunk) int64 {
	var done int64
	for i := range chunks {
		if bitSet(b, i) {
			done += chunks[i].N
		}
	}
	return done
}

func validateChunkManifest(m core.FileManifest) error {
	if !core.ValidHash(m.FileSha) {
		return core.E(core.ErrBadRequest, "chunk manifest: invalid file sha")
	}
	if m.Size < 0 || m.ChunkSize <= 0 || m.ChunkCount < 0 {
		return core.E(core.ErrBadRequest, "chunk manifest: invalid header")
	}
	if m.Size == 0 {
		if m.ChunkCount != 0 || len(m.Chunks) != 0 {
			return core.E(core.ErrBadRequest, "chunk manifest: empty file must have no chunks")
		}
		return nil
	}
	if m.ChunkCount == 0 || len(m.Chunks) != m.ChunkCount {
		return core.E(core.ErrBadRequest, "chunk manifest: chunk count mismatch")
	}
	var off int64
	for i, c := range m.Chunks {
		if c.Index != i || c.Off != off || c.N <= 0 || !core.ValidHash(c.Sha) {
			return core.E(core.ErrBadRequest, "chunk manifest: invalid chunk %d", i)
		}
		if off > m.Size || c.N > m.Size-off {
			return core.E(core.ErrBadRequest, "chunk manifest: chunk %d out of range", i)
		}
		off += c.N
	}
	if off != m.Size {
		return core.E(core.ErrBadRequest, "chunk manifest: size mismatch")
	}
	return nil
}

func loadPartState(path string, m core.FileManifest) (partState, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return partState{}, false
	}
	var st partState
	if err := json.Unmarshal(data, &st); err != nil {
		return partState{}, false
	}
	if st.FileSha != string(m.FileSha) || st.Size != m.Size || st.ChunkSize != m.ChunkSize || st.ChunkCount != m.ChunkCount {
		return partState{}, false
	}
	if len(st.Bitmap) != bitmapLen(m.ChunkCount) {
		return partState{}, false
	}
	return st, true
}

// writeStateAtomic 写临时文件 → sync → close → rename 覆盖 .part.state。
func writeStateAtomic(path string, st partState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return core.E(core.ErrInternal, "chunk state: marshal: %v", err)
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".part.state.*")
	if err != nil {
		return core.E(core.ErrInternal, "chunk state: create tmp: %v", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return core.E(core.ErrInternal, "chunk state: write tmp: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		return core.E(core.ErrInternal, "chunk state: sync tmp: %v", err)
	}
	if err := tmp.Close(); err != nil {
		return core.E(core.ErrInternal, "chunk state: close tmp: %v", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return core.E(core.ErrInternal, "chunk state: rename tmp: %v", err)
	}
	cleanup = false
	return nil
}

// Fetch 下载 task.Manifest 描述的文件到 task.Dst。
func (f *ChunkFetcher) Fetch(ctx context.Context, task ChunkTask) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if f == nil || f.Source == nil {
		return core.E(core.ErrInternal, "chunk fetcher: nil source")
	}
	if task.Dst == "" {
		return core.E(core.ErrBadRequest, "chunk fetcher: empty dst")
	}
	if err := validateChunkManifest(task.Manifest); err != nil {
		return err
	}
	m := task.Manifest
	if err := os.MkdirAll(filepath.Dir(task.Dst), 0o755); err != nil {
		return core.E(core.ErrInternal, "chunk fetcher: mkdir: %v", err)
	}
	part := task.Dst + ".part"
	statePath := task.Dst + ".part.state"

	// 空文件显式分支：直接落 0 字节文件并 rename，不走分块循环。
	if m.Size == 0 && m.ChunkCount == 0 {
		_ = os.Remove(statePath)
		f0, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return core.E(core.ErrInternal, "chunk fetcher: create empty part: %v", err)
		}
		if err := f0.Sync(); err != nil {
			_ = f0.Close()
			return core.E(core.ErrInternal, "chunk fetcher: sync empty part: %v", err)
		}
		if err := f0.Close(); err != nil {
			return core.E(core.ErrInternal, "chunk fetcher: close empty part: %v", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := os.Rename(part, task.Dst); err != nil {
			return core.E(core.ErrInternal, "chunk fetcher: rename empty file: %v", err)
		}
		if task.OnProgress != nil {
			task.OnProgress(0, 0)
		}
		return nil
	}

	state, valid := loadPartState(statePath, m)
	reset := true
	if valid {
		if pst, err := os.Stat(part); err == nil && pst.Mode().IsRegular() && pst.Size() == m.Size {
			reset = false
		}
	}
	var file *os.File
	var err error
	if reset {
		// .part.state 缺失或不匹配：绝不相信 .part 大小，清空重来。
		_ = os.Remove(statePath)
		file, err = os.OpenFile(part, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
		if err != nil {
			return core.E(core.ErrInternal, "chunk fetcher: create part: %v", err)
		}
		if err := file.Truncate(m.Size); err != nil {
			_ = file.Close()
			return core.E(core.ErrInternal, "chunk fetcher: truncate part: %v", err)
		}
		state = newPartState(m)
		if err := writeStateAtomic(statePath, state); err != nil {
			_ = file.Close()
			return err
		}
	} else {
		file, err = os.OpenFile(part, os.O_RDWR, 0o644)
		if err != nil {
			return core.E(core.ErrInternal, "chunk fetcher: open part: %v", err)
		}
	}
	fileClosed := false
	closeFile := func() {
		if !fileClosed {
			fileClosed = true
			_ = file.Close()
		}
	}
	defer closeFile()

	var stateMu sync.Mutex
	var progressMu sync.Mutex
	reportDone := func() {
		if task.OnProgress == nil {
			return
		}
		// 进度回调与位图快照放在同一锁序里，避免并发 worker 乱序上报让进度回退。
		progressMu.Lock()
		stateMu.Lock()
		done := bitmapDone(state.Bitmap, m.Chunks)
		stateMu.Unlock()
		task.OnProgress(done, m.Size)
		progressMu.Unlock()
	}
	reportDone()

	pending := make([]int, 0, m.ChunkCount)
	stateMu.Lock()
	for i := range m.Chunks {
		if !bitSet(state.Bitmap, i) {
			pending = append(pending, i)
		}
	}
	stateMu.Unlock()

	if len(pending) > 0 {
		workers := task.Concurrency
		if workers <= 0 {
			workers = 4
		}
		if workers > len(pending) {
			workers = len(pending)
		}
		attempts := task.MaxAttempts
		if attempts <= 0 {
			attempts = 3
		}
		bufSize := task.Buffer
		if bufSize <= 0 {
			bufSize = 256 << 10
		}
		delay := task.RetryDelay
		if delay == 0 {
			delay = 50 * time.Millisecond
		} else if delay < 0 {
			delay = 0
		}

		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		jobs := make(chan int)
		var wg sync.WaitGroup
		var errMu sync.Mutex
		var firstErr error
		setErr := func(err error) {
			errMu.Lock()
			if firstErr == nil {
				firstErr = err
				cancel()
			}
			errMu.Unlock()
		}

		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				buf := make([]byte, bufSize)
				for idx := range jobs {
					if runCtx.Err() != nil {
						return
					}
					ch := m.Chunks[idx]
					var lastErr error
					ok := false
					for attempt := 1; attempt <= attempts; attempt++ {
						if runCtx.Err() != nil {
							break
						}
						err := f.fetchChunkOnce(runCtx, m.FileSha, ch, file, buf)
						if err == nil {
							ok = true
							break
						}
						if runCtx.Err() != nil {
							break
						}
						lastErr = err
						if isNonRetryableChunkErr(err) {
							break
						}
						if attempt < attempts {
							if !sleepCtx(runCtx, delay) {
								break
							}
						}
					}
					if !ok {
						if runCtx.Err() != nil {
							return
						}
						if lastErr == nil {
							lastErr = core.E(core.ErrInternal, "chunk %d failed", idx)
						}
						setErr(fmt.Errorf("chunk %d: %w", idx, lastErr))
						return
					}
					stateMu.Lock()
					setBit(state.Bitmap, idx)
					serr := writeStateAtomic(statePath, state)
					stateMu.Unlock()
					if serr != nil {
						setErr(serr)
						return
					}
					reportDone()
				}
			}()
		}

		// 分发任务；ctx 取消时停止分发。
	dispatch:
		for _, idx := range pending {
			select {
			case <-runCtx.Done():
				break dispatch
			case jobs <- idx:
			}
		}
		close(jobs)
		wg.Wait()

		errMu.Lock()
		fe := firstErr
		errMu.Unlock()
		if fe != nil {
			closeFile()
			return fe
		}
		if err := ctx.Err(); err != nil {
			closeFile()
			return err
		}
		if err := runCtx.Err(); err != nil {
			closeFile()
			return err
		}
	}

	if err := file.Sync(); err != nil {
		return core.E(core.ErrInternal, "chunk fetcher: sync part: %v", err)
	}
	closeFile()
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// 整文件 sha256 校验；坏数据删除 .part 与位图，下次从头来。
	gotSize, gotSha, err := hashFile(part)
	if err != nil {
		return core.E(core.ErrInternal, "chunk fetcher: verify: %v", err)
	}
	if gotSize != m.Size || gotSha != m.FileSha {
		_ = os.Remove(part)
		_ = os.Remove(statePath)
		if gotSize != m.Size {
			return core.E(core.ErrInternal, "chunk fetcher: sha mismatch: size %d != %d", gotSize, m.Size)
		}
		return core.E(core.ErrInternal, "chunk fetcher: sha mismatch")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := os.Rename(part, task.Dst); err != nil {
		return core.E(core.ErrInternal, "chunk fetcher: rename: %v", err)
	}
	_ = os.Remove(statePath)
	if task.OnProgress != nil {
		task.OnProgress(m.Size, m.Size)
	}
	return nil
}

func isNonRetryableChunkErr(err error) bool {
	switch core.CodeOf(err) {
	case core.ErrNotFound, core.ErrUnauthorized, core.ErrBadRequest, core.ErrRange, core.ErrUnsupported:
		return true
	default:
		return false
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

type chunkFileWriter struct {
	f   *os.File
	off int64
}

func (w *chunkFileWriter) Write(p []byte) (int, error) {
	n, err := w.f.WriteAt(p, w.off)
	w.off += int64(n)
	return n, err
}

// fetchChunkOnce 拉取并校验一个 chunk：io.LimitReader(rc, N+1) 卡死上限防 OOM/超大流，
// 长度必须恰好为 N，sha256 必须等于 manifest 记录的 chunk sha；通过后才算成功。
func (f *ChunkFetcher) fetchChunkOnce(ctx context.Context, fileSha core.Hash, ch core.Chunk, file *os.File, buf []byte) error {
	rc, err := f.Source.OpenChunk(ctx, fileSha, ch.Index)
	if err != nil {
		return err
	}
	if rc == nil {
		return core.E(core.ErrInternal, "chunk %d: nil reader", ch.Index)
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = rc.Close()
		case <-done:
		}
	}()
	limit := io.LimitReader(rc, ch.N+1)
	h := sha256.New()
	w := &chunkFileWriter{f: file, off: ch.Off}
	n, copyErr := io.CopyBuffer(io.MultiWriter(h, w), limit, buf)
	close(done)
	_ = rc.Close()
	if copyErr != nil {
		return copyErr
	}
	if n != ch.N {
		return core.E(core.ErrInternal, "chunk %d: size %d != %d", ch.Index, n, ch.N)
	}
	got := core.Hash(hex.EncodeToString(h.Sum(nil)))
	if got != ch.Sha {
		return core.E(core.ErrInternal, "chunk %d: sha mismatch", ch.Index)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}
