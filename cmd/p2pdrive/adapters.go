package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/Hana-ame/peerdrive/api"
	"github.com/Hana-ame/peerdrive/blob"
	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/identity"
	"github.com/Hana-ame/peerdrive/library"
	peernet "github.com/Hana-ame/peerdrive/net"
	"github.com/Hana-ame/peerdrive/rpc"
	"github.com/Hana-ame/peerdrive/transfer"
)

// ---- rpc 端口适配：rpc 的 Store/Gate 是消费方最小接口，类型与 blob/identity 不完全相同 ----

type rpcStore struct{ *blob.Store }

func (s rpcStore) Stat(sha core.Hash) (rpc.StoreInfo, error) {
	info, err := s.Store.Stat(sha)
	if err != nil {
		return rpc.StoreInfo{}, err
	}
	return rpc.StoreInfo{Sha: info.Sha, Size: info.Size}, nil
}

type rpcGate struct{ gate *identity.Gate }

func (g rpcGate) AdmitHello(offerMeta, token string) (rpc.Caller, error) {
	c, err := g.gate.AdmitHello(offerMeta, token)
	if err != nil {
		return rpc.Caller{}, err
	}
	return rpc.Caller{Scope: c.Scope, ViaPSK: c.ViaPSK}, nil
}

// ---- api 端口适配 ----

// apiLibrary 把 library 的 SafeDest 转发给 api 端口。
type apiLibrary struct{ *library.Library }

func (l apiLibrary) SafeDest(outDir, entryPath string) (string, error) {
	return library.SafeDest(outDir, entryPath)
}

// apiTransfer 把 transfer.Manager 的 []transfer.Job / Wait 转成 api.Job。
type apiTransfer struct{ *transfer.Manager }

func toAPIJob(j transfer.Job) api.Job {
	return api.Job{
		ID:        j.ID,
		Path:      j.Path,
		Sha:       j.Sha,
		Size:      j.Size,
		Done:      j.Done,
		State:     j.State,
		Err:       j.Err,
		Dst:       j.Dst,
		StartedAt: j.StartedAt,
		UpdatedAt: j.UpdatedAt,
	}
}

func (t apiTransfer) Save(ctx context.Context, jobPath string, entry core.Entry, dst string) (string, error) {
	return t.Manager.Save(ctx, jobPath, entry, dst)
}

func (t apiTransfer) List() []api.Job {
	jobs := t.Manager.List()
	out := make([]api.Job, len(jobs))
	for i, j := range jobs {
		out[i] = toAPIJob(j)
	}
	return out
}

func (t apiTransfer) Cancel(id string) error { return t.Manager.Cancel(id) }

func (t apiTransfer) Wait(ctx context.Context, id string) (api.Job, error) {
	j, err := t.Manager.Wait(ctx, id)
	return toAPIJob(j), err
}

// peerRegistry 是按 blob sha 索引的在途远端 rpc.Client 集合。
// api 的 POST /api/transfers 先在 Remote.Resolve 建立 net/rpc 连接，再调 Transfer.Save；
// transfer.Manager 的 Sources 是构造期固定的，所以这里用一个动态 Source 把两者接起来：
// Resolve 注册 client，Release 注销并关闭；transfer 需要时按 sha 取一个 client 调 BlobOpen。
type peerRegistry struct {
	mu      sync.Mutex
	clients map[core.Hash]map[*rpc.Client]struct{}
}

func newPeerRegistry() *peerRegistry {
	return &peerRegistry{clients: make(map[core.Hash]map[*rpc.Client]struct{})}
}

func (r *peerRegistry) add(sha core.Hash, cl *rpc.Client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	set := r.clients[sha]
	if set == nil {
		set = make(map[*rpc.Client]struct{})
		r.clients[sha] = set
	}
	set[cl] = struct{}{}
}

func (r *peerRegistry) remove(sha core.Hash, cl *rpc.Client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	set := r.clients[sha]
	if set == nil {
		return
	}
	delete(set, cl)
	if len(set) == 0 {
		delete(r.clients, sha)
	}
}

func (r *peerRegistry) Name() string { return "peer" }

func (r *peerRegistry) clientFor(sha core.Hash) *rpc.Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	for cl := range r.clients[sha] {
		return cl
	}
	return nil
}

func (r *peerRegistry) Open(ctx context.Context, sha core.Hash, off int64) (io.ReadCloser, error) {
	cl := r.clientFor(sha)
	if cl == nil {
		return nil, core.E(core.ErrNotFound, "no active peer client for blob %s", sha)
	}
	return cl.BlobOpen(ctx, sha, off, 0)
}

// FetchManifest / OpenChunk 让 peerRegistry 满足 transfer.ChunkProvider：
// chunk.v1 的下载任务按 file sha 找到当前在途的 rpc.Client，优先走分块路径。
func (r *peerRegistry) FetchManifest(ctx context.Context, sha core.Hash) (core.FileManifest, error) {
	cl := r.clientFor(sha)
	if cl == nil {
		return core.FileManifest{}, core.E(core.ErrNotFound, "no active peer client for blob %s", sha)
	}
	if !cl.HasCap(core.ChunkCaps) {
		return core.FileManifest{}, core.E(core.ErrUnsupported, "peer does not support %s", core.ChunkCaps)
	}
	return cl.FetchManifest(ctx, sha)
}

func (r *peerRegistry) OpenChunk(ctx context.Context, sha core.Hash, idx int) (io.ReadCloser, error) {
	cl := r.clientFor(sha)
	if cl == nil {
		return nil, core.E(core.ErrNotFound, "no active peer client for blob %s", sha)
	}
	return cl.OpenChunk(ctx, sha, idx)
}

// apiPeerResolver 实现 api.PeerResolver：ParseInvite → net.Dial → rpc hello → share.get → FindEntry。
type apiPeerResolver struct {
	reg    *peerRegistry
	proto  string
	secret string
}

func (r *apiPeerResolver) Resolve(ctx context.Context, uri, path string) (api.PeerEntry, error) {
	inv, err := identity.ParseInvite(uri)
	if err != nil {
		return api.PeerEntry{}, err
	}
	proto := r.proto
	if proto == "" {
		proto = "quic"
	}
	link, err := peernet.New(peernet.Config{
		PeerID: randomPeerID(),
		Proto:  proto,
		Signal: inv.Signal,
		Secret: r.secret,
	})
	if err != nil {
		return api.PeerEntry{}, err
	}
	cleanup := func() {
		_ = link.Close()
	}
	sess, err := link.Dial(ctx, inv.NodeID, peernet.DialOptions{
		Signal:  inv.Signal,
		Proto:   proto,
		Direct:  inv.Direct,
		Timeout: 20 * time.Second,
	})
	if err != nil {
		cleanup()
		return api.PeerEntry{}, err
	}
	cl, err := rpc.Dial(ctx, sess, rpc.ClientOptions{Token: inv.Token})
	if err != nil {
		_ = sess.Close()
		cleanup()
		return api.PeerEntry{}, err
	}
	closeAll := func() {
		_ = cl.Close()
		cleanup()
	}
	snap, err := cl.ShareGet(ctx)
	if err != nil {
		closeAll()
		return api.PeerEntry{}, err
	}
	entry, err := transfer.FindEntry(snap, path)
	if err != nil {
		closeAll()
		return api.PeerEntry{}, err
	}
	r.reg.add(entry.Sha, cl)
	var once sync.Once
	release := func() {
		once.Do(func() {
			r.reg.remove(entry.Sha, cl)
			closeAll()
		})
	}
	return api.PeerEntry{Entry: entry, Release: release}, nil
}

// randomPeerID 生成一次性 PeerJS id（16 位 hex）。
func randomPeerID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("cli-%x", time.Now().UnixNano())
}
