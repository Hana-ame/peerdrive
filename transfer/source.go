// Package transfer 把 core.Entry 的字节从某个 Source 搬到本地目标文件：
// .part 续传、整文件 sha256 校验、原子改名、进度/取消。
//
// 依赖只有 core：不管从哪拿（Source）、不管线上协议（PeerStreamer 由本包声明，
// rpc.Client 直接满足；transfer 不 import rpc）。
package transfer

import (
	"context"
	"io"
	"strings"

	"github.com/Hana-ame/peerdrive/core"
)

// PeerStreamer 是 transfer 对 rpc.Client 的最小需求（接口定义在消费方）。
type PeerStreamer interface {
	BlobOpen(ctx context.Context, sha core.Hash, off, n int64) (io.ReadCloser, error)
}

// Source 是一个可取数的地方（本地 CAS / 对端节点）。Open 从 off 起返回剩余字节流。
type Source interface {
	Name() string
	Open(ctx context.Context, sha core.Hash, off int64) (io.ReadCloser, error)
}

// LocalSource 从本地 blob.Store 取数；Store 的最小需求是 blob.Store.Open(sha, off, n)。
type LocalSource struct {
	Store interface {
		Open(sha core.Hash, off, n int64) (io.ReadCloser, error)
	}
}

// Name 返回源的名字。
func (LocalSource) Name() string { return "local" }

// Open 以 n<=0（=到末尾）打开本地 blob。
func (s LocalSource) Open(_ context.Context, sha core.Hash, off int64) (io.ReadCloser, error) {
	if s.Store == nil {
		return nil, core.E(core.ErrInternal, "local source: nil store")
	}
	return s.Store.Open(sha, off, 0)
}

// PeerSource 从对端节点取数（rpc.Client 实现 PeerStreamer）。
type PeerSource struct {
	Client PeerStreamer
}

// Name 返回源的名字。
func (PeerSource) Name() string { return "peer" }

// Open 以 n<=0（=到末尾）向对端 blob.open；off 即续传位置。
func (p PeerSource) Open(ctx context.Context, sha core.Hash, off int64) (io.ReadCloser, error) {
	if p.Client == nil {
		return nil, core.E(core.ErrInternal, "peer source: nil client")
	}
	return p.Client.BlobOpen(ctx, sha, off, 0)
}

// FindEntry 在 ShareSnapshot 里按 "collection/entrypath" 找一条 Entry。
// 返回的 Entry.Path 是合集内相对路径（不含 collection 前缀），可直接交给 library.SafeDest。
func FindEntry(snap core.ShareSnapshot, path string) (core.Entry, error) {
	if path == "" {
		return core.Entry{}, core.E(core.ErrBadRequest, "empty entry path")
	}
	col, entryPath, ok := strings.Cut(path, "/")
	if !ok || col == "" || entryPath == "" {
		return core.Entry{}, core.E(core.ErrNotFound, "entry %q not found (want collection/entrypath)", path)
	}
	for _, c := range snap.Collections {
		if c.Name != col {
			continue
		}
		for _, e := range c.Entries {
			if e.Path == entryPath {
				return e, nil
			}
		}
		return core.Entry{}, core.E(core.ErrNotFound, "entry %q not found in collection %q", entryPath, col)
	}
	return core.Entry{}, core.E(core.ErrNotFound, "collection %q not found", col)
}
