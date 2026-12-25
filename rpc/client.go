package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/net"
)

// ClientOptions 是 Dial 的参数。
type ClientOptions struct {
	Token          string
	Caps           []string // 默认 ["range"]
	ExpectedNodeID string   // 非空时校验 hello 返回的 node.id，防止直连/广播串台
}

// Client 是 drive 协议客户端：每次调用开一条新流（一条流一个请求），可并发使用。
type Client struct {
	sess  net.Session
	token string
	caps  []string
	seq   atomic.Uint64
	node  core.NodeInfo
	scope string
}

// Dial 在 sess 上立刻跑 hello；失败会关掉 sess 并返回错误（token 无效 → UNAUTHORIZED）。
func Dial(ctx context.Context, sess net.Session, o ClientOptions) (*Client, error) {
	if sess == nil {
		return nil, core.E(core.ErrBadRequest, "nil session")
	}
	if len(o.Caps) == 0 {
		o.Caps = []string{"range", core.ChunkCaps}
	}
	c := &Client{
		sess:  sess,
		token: o.Token,
		caps:  append([]string(nil), o.Caps...),
	}
	res, err := c.hello(ctx)
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	if o.ExpectedNodeID != "" && res.Node.NodeID != o.ExpectedNodeID {
		_ = sess.Close()
		return nil, core.E(core.ErrUnauthorized, "peer nodeID mismatch: got %s, want %s", res.Node.NodeID, o.ExpectedNodeID)
	}
	c.node = res.Node
	c.scope = res.Scope
	return c, nil
}

// Node 返回 hello 换来的对端节点信息。
func (c *Client) Node() core.NodeInfo {
	n := c.node
	n.Caps = append([]string(nil), c.node.Caps...)
	return n
}

// Peer 返回 hello 换来的对端节点信息（Node 的别名）。
func (c *Client) Peer() core.NodeInfo { return c.Node() }

// Scope 返回 hello 换来的共享范围（"all" 或 token 里的 scope）。
func (c *Client) Scope() string { return c.scope }

// HasCap 报告对端 hello.caps 是否声明某能力（例如 core.ChunkCaps）。
func (c *Client) HasCap(name string) bool {
	for _, cap := range c.node.Caps {
		if cap == name {
			return true
		}
	}
	return false
}

// Close 关闭底层会话。
func (c *Client) Close() error { return c.sess.Close() }

// ShareGet 调 share.get：返回当前 scope 的完整共享清单。
// 对端声明 share.page.v1 时自动按游标分页拉取并合并（单页受 1 MiB 帧上限约束）；
// 页间快照版本变化（清单刚被修改）则整体重拉，最多 3 次。旧服务端（无该 cap）走整份回包。
func (c *Client) ShareGet(ctx context.Context) (core.ShareSnapshot, error) {
	if !c.HasCap(core.SharePageCaps) {
		res, err := c.shareGetPage(ctx, core.ShareGetParams{})
		if err != nil {
			return core.ShareSnapshot{}, err
		}
		return res.Snapshot, nil
	}
	for attempt := 0; attempt < 3; attempt++ {
		snap, changed, err := c.shareGetAll(ctx)
		if err != nil {
			return core.ShareSnapshot{}, err
		}
		if !changed {
			return snap, nil
		}
	}
	return core.ShareSnapshot{}, core.E(core.ErrInternal, "share.get: snapshot changed during pagination")
}

// shareGetPage 调一次 share.get。零值参数 = 整份快照；带 After/Limit = 一页。
func (c *Client) shareGetPage(ctx context.Context, p core.ShareGetParams) (core.ShareGetResult, error) {
	raw, err := c.call(ctx, "share.get", p)
	if err != nil {
		return core.ShareGetResult{}, err
	}
	var out core.ShareGetResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return core.ShareGetResult{}, core.E(core.ErrInternal, "bad share.get response: %v", err)
	}
	if out.Snapshot.Collections == nil {
		out.Snapshot.Collections = []core.Collection{}
	}
	return out, nil
}

// shareGetAll 拉完所有分页并合并（跨页的合集按合集名拼接）。changed=true 表示中途版本变了，调用方重试。
func (c *Client) shareGetAll(ctx context.Context) (core.ShareSnapshot, bool, error) {
	merged := core.ShareSnapshot{Collections: []core.Collection{}}
	pos := make(map[string]int)
	first := true
	after := ""
	for {
		page, err := c.shareGetPage(ctx, core.ShareGetParams{After: after, Limit: core.SharePageDefault})
		if err != nil {
			return core.ShareSnapshot{}, false, err
		}
		if first {
			merged.Version = page.Snapshot.Version
			first = false
		} else if page.Snapshot.Version != merged.Version {
			return core.ShareSnapshot{}, true, nil
		}
		for _, col := range page.Snapshot.Collections {
			i, ok := pos[col.Name]
			if !ok {
				i = len(merged.Collections)
				pos[col.Name] = i
				merged.Collections = append(merged.Collections, core.Collection{Name: col.Name, Entries: []core.Entry{}})
			}
			merged.Collections[i].Entries = append(merged.Collections[i].Entries, col.Entries...)
		}
		if page.Next == "" {
			return merged, false, nil
		}
		if page.Next == after {
			return core.ShareSnapshot{}, false, core.E(core.ErrInternal, "bad share.get response: cursor did not advance")
		}
		after = page.Next
	}
}

// Ping 调 ping 并返回客户端侧测得的 RTT（服务端只回自己的时钟）。
func (c *Client) Ping(ctx context.Context) (time.Duration, error) {
	t0 := time.Now()
	if _, err := c.call(ctx, "ping", core.PingParams{}); err != nil {
		return 0, err
	}
	return time.Since(t0), nil
}

// BlobOpen 调 blob.open，返回限长 ReadCloser：最多读 header.N 字节（读不满却 EOF → io.ErrUnexpectedEOF）；
// Close 关流（= 取消，服务端 CopyN 因写失败收尾）。空 blob（N==0）读出 0 字节即 io.EOF。
func (c *Client) BlobOpen(ctx context.Context, sha core.Hash, off, n int64) (io.ReadCloser, error) {
	st, guard, raw, err := c.begin(ctx, "blob.open", core.BlobOpenParams{Sha: sha, Off: off, N: n})
	if err != nil {
		return nil, err
	}
	var hdr core.BlobOpenHeader
	if err := json.Unmarshal(raw, &hdr); err != nil {
		guard.release()
		_ = st.Close()
		return nil, core.E(core.ErrInternal, "bad blob.open header: %v", err)
	}
	if hdr.N < 0 {
		guard.release()
		_ = st.Close()
		return nil, core.E(core.ErrInternal, "bad blob.open header: n=%d", hdr.N)
	}
	return &blobStream{st: st, guard: guard, remain: hdr.N}, nil
}

// ChunkManifest 调 x.chunk.manifest 取一页分块清单。
func (c *Client) ChunkManifest(ctx context.Context, fileSha core.Hash, after, limit int) (core.ChunkManifestResult, error) {
	raw, err := c.call(ctx, "x.chunk.manifest", core.ChunkManifestParams{FileSha: fileSha, After: after, Limit: limit})
	if err != nil {
		return core.ChunkManifestResult{}, err
	}
	var out core.ChunkManifestResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return core.ChunkManifestResult{}, core.E(core.ErrInternal, "bad chunk manifest response: %v", err)
	}
	if out.Chunks == nil {
		out.Chunks = []core.Chunk{}
	}
	return out, nil
}

// FetchManifest 分页拉取完整 FileManifest（自动拼页并校验页间元数据一致）。
func (c *Client) FetchManifest(ctx context.Context, fileSha core.Hash) (core.FileManifest, error) {
	var fm core.FileManifest
	after := 0
	first := true
	for {
		res, err := c.ChunkManifest(ctx, fileSha, after, 0)
		if err != nil {
			return core.FileManifest{}, err
		}
		if res.FileSha != fileSha {
			return core.FileManifest{}, core.E(core.ErrInternal, "bad chunk manifest response: file sha mismatch")
		}
		if first {
			fm = core.FileManifest{
				FileSha: fileSha, Size: res.Size, ChunkSize: res.ChunkSize,
				ChunkCount: res.ChunkCount, Chunks: []core.Chunk{},
			}
			first = false
		} else if res.Size != fm.Size || res.ChunkSize != fm.ChunkSize || res.ChunkCount != fm.ChunkCount {
			return core.FileManifest{}, core.E(core.ErrInternal, "bad chunk manifest response: page metadata mismatch")
		}
		fm.Chunks = append(fm.Chunks, res.Chunks...)
		if len(fm.Chunks) > fm.ChunkCount {
			return core.FileManifest{}, core.E(core.ErrInternal, "bad chunk manifest response: too many chunks")
		}
		if res.Next <= after && res.Next < res.ChunkCount {
			return core.FileManifest{}, core.E(core.ErrInternal, "bad chunk manifest response: next did not advance")
		}
		after = res.Next
		if after >= fm.ChunkCount {
			if len(fm.Chunks) != fm.ChunkCount {
				return core.FileManifest{}, core.E(core.ErrInternal, "bad chunk manifest response: incomplete chunks")
			}
			return fm, nil
		}
		if len(res.Chunks) == 0 {
			return core.FileManifest{}, core.E(core.ErrInternal, "bad chunk manifest response: empty page")
		}
	}
}

// OpenChunk 调 x.chunk.open 按 (fileSha, idx) 取一个 chunk 的字节流。
func (c *Client) OpenChunk(ctx context.Context, fileSha core.Hash, idx int) (io.ReadCloser, error) {
	st, guard, raw, err := c.begin(ctx, "x.chunk.open", core.ChunkOpenParams{FileSha: fileSha, Index: idx})
	if err != nil {
		return nil, err
	}
	var hdr core.ChunkOpenHeader
	if err := json.Unmarshal(raw, &hdr); err != nil {
		guard.release()
		_ = st.Close()
		return nil, core.E(core.ErrInternal, "bad chunk open header: %v", err)
	}
	if hdr.FileSha != fileSha || hdr.Index != idx || !core.ValidHash(hdr.Sha) || hdr.Size < 0 {
		guard.release()
		_ = st.Close()
		return nil, core.E(core.ErrInternal, "bad chunk open header")
	}
	return &blobStream{st: st, guard: guard, remain: hdr.Size}, nil
}

// ---- 内部 ----

func (c *Client) hello(ctx context.Context) (core.HelloResult, error) {
	raw, err := c.call(ctx, "hello", core.HelloParams{V: core.ProtocolVersion, Caps: c.caps, Token: c.token})
	if err != nil {
		return core.HelloResult{}, err
	}
	var out core.HelloResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return core.HelloResult{}, core.E(core.ErrInternal, "bad hello response: %v", err)
	}
	return out, nil
}

// response 是响应首帧的解码壳：{ok, code, msg} + 原始 JSON（再解成具体结果类型）。
type response struct {
	OK   bool
	Code core.ErrCode
	Msg  string
	Raw  json.RawMessage
}

func (r *response) UnmarshalJSON(b []byte) error {
	var env struct {
		OK   bool         `json:"ok"`
		Code core.ErrCode `json:"code"`
		Msg  string       `json:"msg"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return err
	}
	r.OK, r.Code, r.Msg = env.OK, env.Code, env.Msg
	r.Raw = append(r.Raw[:0], b...)
	return nil
}

// call 发一个单帧请求并读完响应首帧（流在返回前关闭）。
func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	st, guard, raw, err := c.begin(ctx, method, params)
	if err != nil {
		return nil, err
	}
	guard.release()
	_ = st.Close()
	return raw, nil
}

// begin 开一条新流 → 写请求帧 → 读响应首帧。
// 成功时调用方接管流（Close 或包成 blobStream）；失败时流已关闭。
func (c *Client) begin(ctx context.Context, method string, params any) (net.Stream, *ctxGuard, json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	st, err := c.sess.OpenStream(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("rpc %s: open stream: %w", method, err)
	}
	g := guardCtx(ctx, st)
	fail := func(e error) (net.Stream, *ctxGuard, json.RawMessage, error) {
		g.release()
		_ = st.Close()
		return nil, nil, nil, e
	}

	var payload json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fail(core.E(core.ErrBadRequest, "rpc %s: marshal params: %v", method, err))
		}
		payload = b
	}
	req := core.Request{V: core.ProtocolVersion, M: method, ID: c.seq.Add(1), P: payload}
	if err := core.WriteMsg(st, req); err != nil {
		return fail(fmt.Errorf("rpc %s: write request: %w", method, err))
	}
	var resp response
	if err := core.ReadMsg(st, &resp); err != nil {
		return fail(fmt.Errorf("rpc %s: read response: %w", method, err))
	}
	if !resp.OK {
		code := resp.Code
		if code == "" {
			code = core.ErrInternal
		}
		return fail(core.E(code, "%s", resp.Msg))
	}
	return st, g, resp.Raw, nil
}

// ctxGuard 在 ctx 结束（或 release）之前守着一条流：ctx 取消时关流，让阻塞的读写立刻返回。
type ctxGuard struct {
	done chan struct{}
	once sync.Once
}

func guardCtx(ctx context.Context, st io.Closer) *ctxGuard {
	g := &ctxGuard{done: make(chan struct{})}
	go func() {
		select {
		case <-ctx.Done():
			_ = st.Close()
		case <-g.done:
		}
	}()
	return g
}

func (g *ctxGuard) release() {
	g.once.Do(func() { close(g.done) })
}

// blobStream 是 blob.open 的数据段：只读 remain 字节；Close 取消流。
type blobStream struct {
	st     net.Stream
	guard  *ctxGuard
	remain int64
	once   sync.Once
}

func (b *blobStream) Read(p []byte) (int, error) {
	if b.remain <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > b.remain {
		p = p[:b.remain]
	}
	n, err := b.st.Read(p)
	b.remain -= int64(n)
	if err == io.EOF {
		if b.remain > 0 {
			return n, io.ErrUnexpectedEOF // 服务端提前关流：读不满 N 字节
		}
		if n > 0 {
			return n, nil
		}
	}
	return n, err
}

func (b *blobStream) Close() error {
	var err error
	b.once.Do(func() {
		b.guard.release()
		err = b.st.Close()
	})
	return err
}
