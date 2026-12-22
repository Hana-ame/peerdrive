package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// saveOne 执行一次保存，返回终态（done | failed | canceled）、已落盘字节数、失败原因。
//
//  1. MkdirAll(dir(dst))；part = dst + ".part"
//  2. 续传定位：已有 part 大小 = done；> Size 截断重置；== Size 直接去校验
//  3. done < Size：逐个 Source 尝试（src.Open(sha, done)），都失败 → failed（保留 part）
//  4. 拷贝到 part（时间节流 200ms 发 progress）；ctx 取消 → canceled（保留 part）
//  5. sync → close → 重开 part 整文件 sha256 比对 entry.Sha 与 size；不符 → 删 part，failed
//  6. os.Rename(part, dst) → done
func (m *Manager) saveOne(ctx context.Context, j *job, entry core.Entry) (state string, done int64, errMsg string) {
	dst := j.snapshot().Dst
	part := dst + ".part"

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return StateFailed, 0, "mkdir: " + err.Error()
	}

	// 续传定位（done 永远 <= entry.Size）。
	if st, err := os.Stat(part); err == nil {
		done = st.Size()
		if done > entry.Size {
			if terr := os.Truncate(part, 0); terr != nil {
				return StateFailed, 0, "truncate part: " + terr.Error()
			}
			done = 0
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return StateFailed, 0, "stat part: " + err.Error()
	}

	// 打开 .part（不存在则创建）并定位到 done。空文件（Size==0）也要落地成 0 字节 part。
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return StateFailed, done, "open part: " + err.Error()
	}
	closed := false
	closeF := func() {
		if !closed {
			closed = true
			_ = f.Close()
		}
	}
	defer closeF()
	if err := f.Truncate(done); err != nil {
		return StateFailed, done, "truncate part: " + err.Error()
	}
	if _, err := f.Seek(done, io.SeekStart); err != nil {
		return StateFailed, done, "seek part: " + err.Error()
	}

	// 取剩余字节。
	if done < entry.Size {
		rc, srcErr, canceled := m.openSource(ctx, entry.Sha, done)
		if canceled {
			return StateCanceled, done, ""
		}
		if rc == nil {
			if srcErr == nil {
				srcErr = core.E(core.ErrInternal, "no source configured")
			}
			return StateFailed, done, "open source: " + srcErr.Error()
		}

		// 取消时主动关掉源（让阻塞在 Read 上的源也能立刻返回）。
		var rcOnce sync.Once
		closeRC := func() { rcOnce.Do(func() { _ = rc.Close() }) }
		watchDone := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				closeRC()
			case <-watchDone:
			}
		}()

		copyErr := m.copyPart(ctx, j, f, rc, entry.Size, &done)
		close(watchDone)
		closeRC()

		if ctx.Err() != nil {
			return StateCanceled, done, ""
		}
		if copyErr != nil {
			return StateFailed, done, "copy: " + copyErr.Error()
		}
	}

	// 落盘并关文件。
	if err := f.Sync(); err != nil {
		return StateFailed, done, "sync: " + err.Error()
	}
	closed = true
	if err := f.Close(); err != nil {
		return StateFailed, done, "close part: " + err.Error()
	}
	if ctx.Err() != nil {
		return StateCanceled, done, ""
	}

	// 校验：重开 part 从头算整文件 sha256 并比对 sha 与 size。
	gotSize, gotSha, err := hashFile(part)
	if err != nil {
		return StateFailed, done, "verify: " + err.Error()
	}
	if gotSize != entry.Size || gotSha != entry.Sha {
		_ = os.Remove(part) // 坏数据不留：下次从头来
		if gotSize != entry.Size {
			return StateFailed, done, fmt.Sprintf("sha mismatch: size %d != %d", gotSize, entry.Size)
		}
		return StateFailed, done, "sha mismatch"
	}
	if ctx.Err() != nil {
		return StateCanceled, done, ""
	}

	// 原子改名（POSIX rename / Windows MoveFileEx 都覆盖旧 dst）。
	if err := os.Rename(part, dst); err != nil {
		return StateFailed, done, "rename: " + err.Error()
	}
	return StateDone, entry.Size, ""
}

// openSource 按 Options.Sources 的顺序逐个尝试打开（从 off 起）。
// 全部失败返回 (nil, lastErr, false)；ctx 取消返回 canceled=true。
func (m *Manager) openSource(ctx context.Context, sha core.Hash, off int64) (rc io.ReadCloser, lastErr error, canceled bool) {
	for _, src := range m.opts.Sources {
		if ctx.Err() != nil {
			return nil, nil, true
		}
		if src == nil {
			continue
		}
		r, err := src.Open(ctx, sha, off)
		if err == nil && r != nil {
			return r, nil, false
		}
		if err == nil {
			err = core.E(core.ErrInternal, "source %s returned nil reader", src.Name())
		}
		lastErr = err
	}
	return nil, lastErr, false
}

// copyPart 从 rc 往 f 追加拷贝，最多到 total 字节；每 progressEvery 发一次 progress。
// 返回非 nil error 表示源/落盘出错；ctx 取消由调用方按 ctx.Err() 分类。
func (m *Manager) copyPart(ctx context.Context, j *job, f *os.File, rc io.Reader, total int64, done *int64) error {
	buf := make([]byte, m.opts.Buffer)
	lastEmit := time.Now()
	for *done < total {
		if err := ctx.Err(); err != nil {
			return err
		}
		nr, rerr := rc.Read(buf)
		if nr > 0 {
			chunk := buf[:nr]
			if rem := total - *done; int64(len(chunk)) > rem {
				chunk = chunk[:rem] // 源给多了：只取到 Size 为止
			}
			if _, werr := f.Write(chunk); werr != nil {
				return werr
			}
			*done += int64(len(chunk))
			if now := time.Now(); now.Sub(lastEmit) >= progressEvery {
				lastEmit = now
				m.reportProgress(j, *done)
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
	return nil
}

// hashFile 从头流式算整文件 sha256，返回大小与哈希。
func hashFile(path string) (int64, core.Hash, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.CopyBuffer(h, f, make([]byte, 256<<10))
	if err != nil {
		return 0, "", err
	}
	return n, core.Hash(hex.EncodeToString(h.Sum(nil))), nil
}
