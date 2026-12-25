// Package rpc 实现 drive 线上协议 v1（4 个方法：hello / share.get / blob.open / ping）的服务端与客户端。
//
// 一条流一个请求：首帧 = 4 字节大端长度 + JSON 请求（core.WriteMsg / ReadMsg）；
// 成功响应首帧 = {"ok":true, ...方法字段平铺}；错误 = {"ok":false,"code","msg"}；
// blob.open 成功后同一流紧跟 N 字节原始数据。
//
// 依赖：net（Session/Stream）、core；对 library / blob / identity 的需求用消费方接口声明
// （Library / Store / Gate），测试里用 fake 依赖，不 import 上层。
package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/net"
)

// Library 是 rpc 对 library.Library 的最小需求（消费方声明；*library.Library 直接满足）。
// Allows 返回 (false, nil) 表示 sha 不在 scope 的共享面里；scope 非法/合集缺失/损坏返回 error。
type Library interface {
	SnapshotFor(scope string) (core.ShareSnapshot, error)
	Allows(scope string, sha core.Hash) (bool, error)
}

// StoreInfo 是 Store.Stat 的最小结果（rpc 只用到 Size）。
type StoreInfo struct {
	Sha  core.Hash
	Size int64
}

// Store 是 rpc 对 blob.Store 的最小需求（消费方声明）。
type Store interface {
	Stat(sha core.Hash) (StoreInfo, error)
	Open(sha core.Hash, off, n int64) (io.ReadCloser, error)
}

// ChunkStore 是 blob.Store 的分块扩展能力（可选；store 实现它时 hello.caps 声明 chunk.v1）。
type ChunkStore interface {
	ManifestPage(fileSha core.Hash, after, limit int) (core.ChunkManifestResult, error)
	OpenChunk(fileSha core.Hash, idx int) (core.Chunk, io.ReadCloser, error)
}

// Caller 是 hello 换来的调用方身份（由 Gate 决定）。
type Caller struct {
	Scope  string // "all" 或 token 里的 scope
	ViaPSK bool
}

// Gate 是 rpc 对 identity.Gate 的最小需求（消费方声明）。
type Gate interface {
	AdmitHello(offerMeta, token string) (Caller, error)
}

// GateFunc 把函数适配成 Gate（wiring 时桥接 identity.Gate 用）。
type GateFunc func(offerMeta, token string) (Caller, error)

// AdmitHello 实现 Gate。
func (f GateFunc) AdmitHello(offerMeta, token string) (Caller, error) {
	if f == nil {
		return Caller{}, core.E(core.ErrUnauthorized, "no gate configured")
	}
	return f(offerMeta, token)
}

// Deps 是 Server 的构造参数。
type Deps struct {
	NodeID string
	Proto  string
	Caps   []string // 默认 ["sha256","range"]
	Store  Store
	Lib    Library
	Gate   Gate
	Logger *slog.Logger
}

// Server 是 drive 协议服务端：每会话一个 caller 状态，每流 1 goroutine。
type Server struct {
	deps   Deps
	logger *slog.Logger
}

// NewServer 构造 Server；Caps / Logger 缺省补默认值。
func NewServer(d Deps) *Server {
	if len(d.Caps) == 0 {
		d.Caps = []string{"sha256", "range"}
	}
	d.Caps = append([]string(nil), d.Caps...)
	if _, ok := d.Store.(ChunkStore); ok {
		has := false
		for _, c := range d.Caps {
			if c == core.ChunkCaps {
				has = true
				break
			}
		}
		if !has {
			d.Caps = append(d.Caps, core.ChunkCaps)
		}
	}
	// share.get 游标分页是服务端内置能力（additive）：始终声明。
	hasSharePage := false
	for _, c := range d.Caps {
		if c == core.SharePageCaps {
			hasSharePage = true
			break
		}
	}
	if !hasSharePage {
		d.Caps = append(d.Caps, core.SharePageCaps)
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Server{deps: d, logger: logger}
}

// sessionState 是一条会话的 hello 结果（首次 hello 后固定）。
type sessionState struct {
	mu        sync.Mutex
	helloDone bool
	caller    Caller
}

func (s *sessionState) get() (Caller, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.caller, s.helloDone
}

// ServeSession 循环 sess.AcceptStream() 并给每条流起一个 goroutine 处理，直到会话关闭或 ctx 结束。
// 会话关闭（sess.Done()）返回 nil；ctx 结束返回 ctx.Err()。
func (s *Server) ServeSession(ctx context.Context, sess net.Session) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ss := &sessionState{}
	for {
		st, err := sess.AcceptStream()
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			select {
			case <-sess.Done():
				return nil
			default:
				return err
			}
		}
		go s.handleStream(ctx, sess, st, ss)
	}
}

// ---- 响应壳（ok:true 与 core 里的结果 struct 平铺） ----

type helloResponse struct {
	OK bool `json:"ok"`
	core.HelloResult
}

type shareGetResponse struct {
	OK bool `json:"ok"`
	core.ShareGetResult
}

type blobOpenResponse struct {
	OK bool `json:"ok"`
	core.BlobOpenHeader
}

type pingResponse struct {
	OK bool `json:"ok"`
	core.PingResult
}

type chunkManifestResponse struct {
	OK bool `json:"ok"`
	core.ChunkManifestResult
}

type chunkOpenResponse struct {
	OK bool `json:"ok"`
	core.ChunkOpenHeader
}

// handleStream 处理一条流上的一个请求。
func (s *Server) handleStream(ctx context.Context, sess net.Session, st net.Stream, ss *sessionState) {
	defer func() { _ = st.Close() }()

	var req core.Request
	if err := core.ReadMsg(st, &req); err != nil {
		// 坏帧 / 非法 JSON（ReadMsg 统一归为 BAD_REQUEST）→ 按 wire 约定回 UNSUPPORTED 并关流。
		if core.CodeOf(err) == core.ErrBadRequest {
			s.writeErr(st, core.ErrUnsupported, "malformed request")
		}
		return
	}
	if req.V != core.ProtocolVersion {
		s.writeErr(st, core.ErrUnsupported, "unsupported protocol version %d", req.V)
		return
	}

	if req.M == "hello" {
		s.handleHello(sess, st, ss, req.P)
		return
	}

	caller, ok := ss.get()
	if !ok {
		// hello 之前调其它方法 → UNAUTHORIZED
		s.writeErr(st, core.ErrUnauthorized, "hello required before %q", req.M)
		return
	}

	switch req.M {
	case "share.get":
		s.handleShareGet(st, caller, req.P)
	case "blob.open":
		s.handleBlobOpen(st, caller, req.P)
	case "x.chunk.manifest":
		s.handleChunkManifest(st, caller, req.P)
	case "x.chunk.open":
		s.handleChunkOpen(st, caller, req.P)
	case "ping":
		s.handlePing(st)
	default:
		s.writeErr(st, core.ErrUnsupported, "unsupported method %q", req.M)
	}
}

func (s *Server) handleHello(sess net.Session, st net.Stream, ss *sessionState, raw json.RawMessage) {
	var p core.HelloParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			s.writeErr(st, core.ErrBadRequest, "bad hello params")
			return
		}
	}
	if p.V != core.ProtocolVersion {
		s.writeErr(st, core.ErrUnsupported, "unsupported protocol version %d", p.V)
		return
	}

	ss.mu.Lock()
	if ss.helloDone {
		ss.mu.Unlock()
		s.writeErr(st, core.ErrBadRequest, "duplicate hello")
		return
	}
	gate := s.deps.Gate
	var caller Caller
	var err error
	if gate == nil {
		err = core.E(core.ErrUnauthorized, "no gate configured")
	} else {
		caller, err = gate.AdmitHello(sess.OfferMeta(), p.Token)
	}
	if err != nil {
		ss.mu.Unlock()
		code := core.ErrUnauthorized
		if ce, ok := err.(*core.Error); ok && ce != nil && ce.Code != "" {
			code = ce.Code
		}
		s.logger.Debug("rpc: hello rejected", "peer", sess.PeerID(), "err", err)
		s.writeErr(st, code, "hello rejected")
		return
	}
	ss.caller = caller
	ss.helloDone = true
	scope := caller.Scope
	ss.mu.Unlock()

	resp := helloResponse{
		OK: true,
		HelloResult: core.HelloResult{
			Node:  core.NodeInfo{NodeID: s.deps.NodeID, Proto: s.deps.Proto, Caps: s.deps.Caps},
			Scope: scope,
		},
	}
	if err := core.WriteMsg(st, resp); err != nil {
		s.logger.Debug("rpc: write hello response", "err", err)
	}
}

// handleShareGet 返回当前 scope 的共享快照。
// 无参数（零值）= 整份快照（v1 兼容）；带 after/limit 时用 core.PaginateShareSnapshot 分页，
// 回包 Next 非空表示还有下一页。每页 ≤ 1 MiB 帧上限以内（单页条数有上限）。
func (s *Server) handleShareGet(st net.Stream, caller Caller, raw json.RawMessage) {
	var p core.ShareGetParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			s.writeErr(st, core.ErrBadRequest, "bad share.get params")
			return
		}
	}
	if s.deps.Lib == nil {
		s.writeErr(st, core.ErrInternal, "no library configured")
		return
	}
	snap, err := s.deps.Lib.SnapshotFor(caller.Scope)
	if err != nil {
		s.writeErrCode(st, err)
		return
	}
	if snap.Collections == nil {
		snap.Collections = []core.Collection{}
	}
	res := core.ShareGetResult{Snapshot: snap}
	if p.After != "" || p.Limit != 0 {
		page, next, err := core.PaginateShareSnapshot(snap, p.After, p.Limit)
		if err != nil {
			s.writeErrCode(st, err)
			return
		}
		res = core.ShareGetResult{Snapshot: page, Next: next}
	}
	if err := core.WriteMsg(st, shareGetResponse{OK: true, ShareGetResult: res}); err != nil {
		s.logger.Debug("rpc: write share.get response", "err", err)
	}
}

// checkAllow 校验 caller.Scope 是否有权访问 sha：不在 scope → NOT_FOUND；
// scope/合集本身的问题保留原始错误码（BAD_REQUEST / NOT_FOUND / INTERNAL），不一律吞成 NOT_FOUND。
func (s *Server) checkAllow(scope string, sha core.Hash, what string) error {
	ok, err := s.deps.Lib.Allows(scope, sha)
	if err != nil {
		s.logger.Debug("rpc: scope check failed", "scope", scope, "sha", sha, "err", err)
		return err
	}
	if !ok {
		return core.E(core.ErrNotFound, "%s not found", what)
	}
	return nil
}

func (s *Server) handleBlobOpen(st net.Stream, caller Caller, raw json.RawMessage) {
	var p core.BlobOpenParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			s.writeErr(st, core.ErrBadRequest, "bad blob.open params")
			return
		}
	}
	if s.deps.Lib == nil || s.deps.Store == nil {
		s.writeErr(st, core.ErrInternal, "no store/library configured")
		return
	}

	// 1) 不在当前 scope 的共享清单里 → NOT_FOUND（不暴露"存在但无权"）；scope/合集配置错误保留原错误码。
	if err := s.checkAllow(caller.Scope, p.Sha, "blob"); err != nil {
		s.writeErrCode(st, err)
		return
	}

	// 2) Stat 拿 size。
	info, err := s.deps.Store.Stat(p.Sha)
	if err != nil {
		if isNotFound(err) {
			s.writeErr(st, core.ErrNotFound, "blob not found")
		} else {
			s.logger.Debug("rpc: blob stat failed", "sha", p.Sha, "err", err)
			s.writeErr(st, core.ErrInternal, "blob stat failed")
		}
		return
	}

	// 3) range 校验：off ∈ [0, size]；n<=0 = 到末尾；n 超出剩余部分则 clamp。
	if p.Off < 0 || p.Off > info.Size {
		s.writeErr(st, core.ErrRange, "offset %d out of range [0,%d]", p.Off, info.Size)
		return
	}
	n2 := info.Size - p.Off
	if p.N > 0 && p.N < n2 {
		n2 = p.N
	}

	rc, err := s.deps.Store.Open(p.Sha, p.Off, n2)
	if err != nil {
		switch {
		case isNotFound(err):
			s.writeErr(st, core.ErrNotFound, "blob not found")
		case core.CodeOf(err) == core.ErrRange:
			s.writeErr(st, core.ErrRange, "range not satisfiable")
		default:
			s.logger.Debug("rpc: blob open failed", "sha", p.Sha, "err", err)
			s.writeErr(st, core.ErrInternal, "blob open failed")
		}
		return
	}
	defer func() { _ = rc.Close() }()

	// 4) 写 header（ok:true + BlobOpenHeader）→ CopyN 原始字节。
	hdr := blobOpenResponse{
		OK: true,
		BlobOpenHeader: core.BlobOpenHeader{
			Sha:  p.Sha,
			Size: info.Size,
			Off:  p.Off,
			N:    n2,
		},
	}
	if err := core.WriteMsg(st, hdr); err != nil {
		s.logger.Debug("rpc: write blob.open header", "err", err)
		return
	}
	if n2 == 0 {
		return
	}
	if _, err := io.CopyN(st, rc, n2); err != nil {
		// 中段错：直接关流（客户端按"读不满 n 字节"判失败）。
		s.logger.Debug("rpc: blob stream aborted", "sha", p.Sha, "err", err)
		return
	}
}

func (s *Server) handlePing(st net.Stream) {
	resp := pingResponse{OK: true, PingResult: core.PingResult{T: time.Now().UnixNano()}}
	if err := core.WriteMsg(st, resp); err != nil {
		s.logger.Debug("rpc: write ping response", "err", err)
	}
}

func (s *Server) handleChunkManifest(st net.Stream, caller Caller, raw json.RawMessage) {
	var p core.ChunkManifestParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			s.writeErr(st, core.ErrBadRequest, "bad x.chunk.manifest params")
			return
		}
	}
	if s.deps.Lib == nil || s.deps.Store == nil {
		s.writeErr(st, core.ErrInternal, "no store/library configured")
		return
	}
	cs, ok := s.deps.Store.(ChunkStore)
	if !ok {
		s.writeErr(st, core.ErrUnsupported, "chunk capability not supported")
		return
	}
	if err := s.checkAllow(caller.Scope, p.FileSha, "file"); err != nil {
		s.writeErrCode(st, err)
		return
	}
	res, err := cs.ManifestPage(p.FileSha, p.After, p.Limit)
	if err != nil {
		if isNotFound(err) {
			s.writeErr(st, core.ErrNotFound, "file not found")
			return
		}
		s.writeErrCode(st, err)
		return
	}
	if res.Chunks == nil {
		res.Chunks = []core.Chunk{}
	}
	if err := core.WriteMsg(st, chunkManifestResponse{OK: true, ChunkManifestResult: res}); err != nil {
		s.logger.Debug("rpc: write chunk manifest response", "err", err)
	}
}

func (s *Server) handleChunkOpen(st net.Stream, caller Caller, raw json.RawMessage) {
	var p core.ChunkOpenParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			s.writeErr(st, core.ErrBadRequest, "bad x.chunk.open params")
			return
		}
	}
	if s.deps.Lib == nil || s.deps.Store == nil {
		s.writeErr(st, core.ErrInternal, "no store/library configured")
		return
	}
	cs, ok := s.deps.Store.(ChunkStore)
	if !ok {
		s.writeErr(st, core.ErrUnsupported, "chunk capability not supported")
		return
	}
	if err := s.checkAllow(caller.Scope, p.FileSha, "file"); err != nil {
		s.writeErrCode(st, err)
		return
	}
	ch, rc, err := cs.OpenChunk(p.FileSha, p.Index)
	if err != nil {
		switch {
		case isNotFound(err):
			s.writeErr(st, core.ErrNotFound, "chunk not found")
		default:
			s.writeErrCode(st, err)
		}
		return
	}
	defer func() { _ = rc.Close() }()
	hdr := chunkOpenResponse{OK: true, ChunkOpenHeader: core.ChunkOpenHeader{
		FileSha: p.FileSha,
		Index:   ch.Index,
		Sha:     ch.Sha,
		Size:    ch.N,
	}}
	if err := core.WriteMsg(st, hdr); err != nil {
		s.logger.Debug("rpc: write chunk open header", "err", err)
		return
	}
	if ch.N == 0 {
		return
	}
	if _, err := io.CopyN(st, rc, ch.N); err != nil {
		s.logger.Debug("rpc: chunk stream aborted", "file", p.FileSha, "idx", p.Index, "err", err)
	}
}

// writeErr 写一条错误响应帧 {"ok":false,"code","msg"}。
func (s *Server) writeErr(w io.Writer, code core.ErrCode, format string, args ...any) {
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	if err := core.WriteMsg(w, core.ErrorResponse{OK: false, Code: code, Msg: msg}); err != nil {
		s.logger.Debug("rpc: write error response", "err", err)
	}
}

// writeErrCode 把任意 error 映射成错误响应（未分类的错误只回 INTERNAL，细节进日志）。
func (s *Server) writeErrCode(w io.Writer, err error) {
	switch code := core.CodeOf(err); code {
	case core.ErrBadRequest, core.ErrUnauthorized, core.ErrNotFound, core.ErrRange, core.ErrUnsupported:
		s.writeErr(w, code, "%s", err.Error())
	default:
		s.logger.Debug("rpc: internal error", "err", err)
		s.writeErr(w, core.ErrInternal, "internal error")
	}
}

func isNotFound(err error) bool {
	return core.CodeOf(err) == core.ErrNotFound || errors.Is(err, os.ErrNotExist)
}
