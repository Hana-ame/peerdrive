//go:build !windows

package library

import (
	"os"
	"path/filepath"
	"syscall"

	"github.com/Hana-ame/peerdrive/core"
)

// withLock 用 <dir>/.lock 上的排他 flock 串行化 read-modify-write（进程内与跨进程都生效）。
func withLock(dir string, fn func() error) error {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return core.E(core.ErrInternal, "library: open lock: %v", err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return core.E(core.ErrInternal, "library: flock: %v", err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck
	return fn()
}
