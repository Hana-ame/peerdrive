package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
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
type regClient struct {
	cl     *rpc.Client
	closed atomic.Bool
}

type peerRegistry struct {
	mu      sync.Mutex
	clients map[core.Hash][]*regClient
}

func newPeerRegistry() *peerRegistry {
	return &peerRegistry{clients: make(map[core.Hash][]*regClient)}
}

func (r *peerRegistry) add(sha core.Hash, cl *rpc.Client) *regClient {
	rc := &regClient{cl: cl}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clients[sha] = append(r.clients[sha], rc)
	return rc
}

func (r *peerRegistry) remove(sha core.Hash, rc *regClient) {
	if rc == nil {
		return
	}
	rc.closed.Store(true)
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.clients[sha]
	for i, item := range list {
		if item == rc {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(r.clients, sha)
	} else {
		r.clients[sha] = list
	}
}

func (r *peerRegistry) Name() string { return "peer" }

// liveClients 返回当前 sha 下全部未关闭的 client（按注册倒序，最新建立的连接优先，避免挑到将要关闭的旧连接）。
func (r *peerRegistry) liveClients(sha core.Hash) []*rpc.Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.clients[sha]
	if len(list) == 0 {
		return nil
	}
	out := make([]*rpc.Client, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		if !list[i].closed.Load() {
			out = append(out, list[i].cl)
		}
	}
	return out
}

func (r *peerRegistry) Open(ctx context.Context, sha core.Hash, off int64) (io.ReadCloser, error) {
	cls := r.liveClients(sha)
	if len(cls) == 0 {
		return nil, core.E(core.ErrNotFound, "no active peer client for blob %s", sha)
	}
	var lastErr error
	for _, cl := range cls {
		rc, err := cl.BlobOpen(ctx, sha, off, 0)
		if err == nil {
			return rc, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// FetchManifest / OpenChunk 让 peerRegistry 满足 transfer.ChunkProvider：
// chunk.v1 的下载任务按 file sha 依次尝试在途的活跃 rpc.Client，任一连接关闭时自动回退下一个活跃连接。
func (r *peerRegistry) FetchManifest(ctx context.Context, sha core.Hash) (core.FileManifest, error) {
	cls := r.liveClients(sha)
	if len(cls) == 0 {
		return core.FileManifest{}, core.E(core.ErrNotFound, "no active peer client for blob %s", sha)
	}
	var lastErr error
	supported := false
	for _, cl := range cls {
		if !cl.HasCap(core.ChunkCaps) {
			continue
		}
		supported = true
		m, err := cl.FetchManifest(ctx, sha)
		if err == nil {
			return m, nil
		}
		lastErr = err
	}
	if !supported {
		return core.FileManifest{}, core.E(core.ErrUnsupported, "peer does not support %s", core.ChunkCaps)
	}
	return core.FileManifest{}, lastErr
}

func (r *peerRegistry) OpenChunk(ctx context.Context, sha core.Hash, idx int) (io.ReadCloser, error) {
	cls := r.liveClients(sha)
	if len(cls) == 0 {
		return nil, core.E(core.ErrNotFound, "no active peer client for blob %s", sha)
	}
	var lastErr error
	for _, cl := range cls {
		rc, err := cl.OpenChunk(ctx, sha, idx)
		if err == nil {
			return rc, nil
		}
		lastErr = err
	}
	return nil, lastErr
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
		Directs: inv.AllDirects(),
		Timeout: 20 * time.Second,
	})
	if err != nil {
		cleanup()
		return api.PeerEntry{}, err
	}
	cl, err := rpc.Dial(ctx, sess, rpc.ClientOptions{Token: inv.Token, ExpectedNodeID: inv.NodeID})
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
	rc := r.reg.add(entry.Sha, cl)
	var once sync.Once
	release := func() {
		once.Do(func() {
			r.reg.remove(entry.Sha, rc)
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
