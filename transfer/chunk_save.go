package transfer

import (
	"context"
	"sync"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// tryChunkSave 在配置了 ChunkProviders 且能取到匹配 entry 的完整 manifest 时，
// 用 ChunkFetcher 执行保存。返回 handled=false 表示没有可用分块端，由调用方
// 回退旧的 saveOne/Source 路径（旧节点缺少 chunk.v1 或取 manifest 失败）。
func (m *Manager) tryChunkSave(ctx context.Context, j *job, entry core.Entry) (state string, done int64, errMsg string, handled bool) {
	if len(m.opts.ChunkProviders) == 0 {
		return "", 0, "", false
	}
	dst := j.snapshot().Dst
	for _, provider := range m.opts.ChunkProviders {
		if provider == nil {
			continue
		}
		if ctx.Err() != nil {
			return StateCanceled, 0, "", true
		}
		fm, err := provider.FetchManifest(ctx, entry.Sha)
		if err != nil {
			// 旧对端 / 该 sha 不在这个 provider 上：尝试下一个或回退普通 Source。
			continue
		}
		if fm.FileSha != entry.Sha || fm.Size != entry.Size {
			continue
		}

		var mu sync.Mutex
		var lastEmit time.Time
		lastDone := int64(0)
		onProgress := func(d, _ int64) {
			mu.Lock()
			lastDone = d
			emit := time.Since(lastEmit) >= progressEvery
			if emit {
				lastEmit = time.Now()
			}
			mu.Unlock()
			if emit {
				m.reportProgress(j, d)
			}
		}
		err = (&ChunkFetcher{Source: provider}).Fetch(ctx, ChunkTask{
			Dst:         dst,
			Manifest:    fm,
			Concurrency: m.opts.ChunkConcurrency,
			MaxAttempts: m.opts.ChunkMaxAttempts,
			Buffer:      m.opts.Buffer,
			OnProgress:  onProgress,
		})
		mu.Lock()
		done = lastDone
		mu.Unlock()
		if err == nil {
			return StateDone, fm.Size, "", true
		}
		if ctx.Err() != nil {
			return StateCanceled, done, "", true
		}
		return StateFailed, done, err.Error(), true
	}
	return "", 0, "", false
}
