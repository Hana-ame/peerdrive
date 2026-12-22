//go:build windows

package library

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"github.com/Hana-ame/peerdrive/core"
)

const (
	lockfileExclusiveLock = 0x00000002
	lockRangeBytes        = 1
)

// withLock 用 <dir>/.lock 上的 LockFileEx 排他锁串行化 read-modify-write（阻塞等待）。
func withLock(dir string, fn func() error) error {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return core.E(core.ErrInternal, "library: open lock: %v", err)
	}
	defer f.Close()
	lockFileEx := syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")
	unlockFileEx := syscall.NewLazyDLL("kernel32.dll").NewProc("UnlockFileEx")
	var ol syscall.Overlapped
	r1, _, e1 := lockFileEx.Call(f.Fd(), lockfileExclusiveLock, 0, lockRangeBytes, 0, uintptr(unsafe.Pointer(&ol)))
	if r1 == 0 {
		return core.E(core.ErrInternal, "library: LockFileEx: %v", e1)
	}
	defer unlockFileEx.Call(f.Fd(), 0, lockRangeBytes, 0, uintptr(unsafe.Pointer(&ol))) //nolint:errcheck
	return fn()
}
