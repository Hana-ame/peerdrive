package rpc_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/net"
	"github.com/Hana-ame/peerdrive/net/memnet"
	"github.com/Hana-ame/peerdrive/rpc"
	"github.com/Hana-ame/peerdrive/transfer"
)

// rpc.Client 必须满足 transfer.PeerStreamer（transfer 不 import rpc）。
var _ transfer.PeerStreamer = (*rpc.Client)(nil)

func shaOf(b []byte) core.Hash {
	h := sha256.Sum256(b)
	return core.Hash(hex.EncodeToString(h[:]))
}

func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*17 + i/241)
	}
	return b
}

// ---- fakes ----

type fakeToken struct {
	scope string
	exp   time.Time // zero = 永不过期
}

// fakeGate 模拟 identity.Gate.AdmitHello：token 不存在/过期/为空（且非 PSK）→ UNAUTHORIZED。
type fakeGate struct {
	mu     sync.Mutex
	tokens map[string]fakeToken
	psk    bool // true：offerMeta 带 auth= 时允许无 token（PSK 会话）
	metas  []string
}

func (g *fakeGate) AdmitHello(offerMeta, token string) (rpc.Caller, error) {
	g.mu.Lock()
	g.metas = append(g.metas, offerMeta)
	psk := g.psk
	t, ok := g.tokens[token]
	g.mu.Unlock()

	if token != "" {
		if !ok {
			return rpc.Caller{}, core.E(core.ErrUnauthorized, "unknown token")
		}
		if !t.exp.IsZero() && time.Now().After(t.exp) {
			return rpc.Caller{}, core.E(core.ErrUnauthorized, "token expired")
		}
		return rpc.Caller{Scope: t.scope}, nil
	}
	if psk && strings.Contains(offerMeta, "auth=") {
		return rpc.Caller{Scope: "all", ViaPSK: true}, nil
	}
	return rpc.Caller{}, core.E(core.ErrUnauthorized, "no token")
}

func (g *fakeGate) lastMeta() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.metas) == 0 {
		return ""
	}
	return g.metas[len(g.metas)-1]
}

type fakeLib struct {
	snapshots map[string]core.ShareSnapshot
	snapErr   error
}

func (l *fakeLib) SnapshotFor(scope string) (core.ShareSnapshot, error) {
	if l.snapErr != nil {
		return core.ShareSnapshot{}, l.snapErr
	}
	if s, ok := l.snapshots[scope]; ok {
		return s, nil
	}
	return core.ShareSnapshot{Version: "0000000000000000", Collections: []core.Collection{}}, nil
}

func (l *fakeLib) Allows(scope string, sha core.Hash) (bool, error) {
	s, ok := l.snapshots[scope]
	if !ok {
		return false, nil
	}
	for _, c := range s.Collections {
		for _, e := range c.Entries {
			if e.Sha == sha {
				return true, nil
			}
		}
	}
	return false, nil
}

type fakeStore struct {
	blobs    map[core.Hash][]byte
	statErr  map[core.Hash]error
	openErr  map[core.Hash]error
	short    map[core.Hash]int // 模拟服务端提前截断：只吐出前 X 字节
	openCall int
	mu       sync.Mutex
}

func (s *fakeStore) Stat(sha core.Hash) (rpc.StoreInfo, error) {
	if err, ok := s.statErr[sha]; ok {
		return rpc.StoreInfo{}, err
	}
	b, ok := s.blobs[sha]
	if !ok {
		return rpc.StoreInfo{}, core.E(core.ErrNotFound, "no blob %s", sha)
	}
	return rpc.StoreInfo{Sha: sha, Size: int64(len(b))}, nil
}

func (s *fakeStore) Open(sha core.Hash, off, n int64) (io.ReadCloser, error) {
	s.mu.Lock()
	s.openCall++
	s.mu.Unlock()
	if err, ok := s.openErr[sha]; ok {
		return nil, err
	}
	b, ok := s.blobs[sha]
	if !ok {
		return nil, core.E(core.ErrNotFound, "no blob %s", sha)
	}
	if off < 0 || off > int64(len(b)) {
		return nil, core.E(core.ErrRange, "bad off %d", off)
	}
	if n <= 0 || off+n > int64(len(b)) {
		n = int64(len(b)) - off
	}
	data := b[off : off+n]
	if cut, ok := s.short[sha]; ok && cut >= 0 && cut < len(data) {
		data = data[:cut]
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// ---- fixture ----

type fixture struct {
	gate  *fakeGate
	lib   *fakeLib
	store *fakeStore
	srv   *rpc.Server

	data     []byte
	small    []byte
	empty    []byte
	shaData  core.Hash
	shaSmall core.Hash
	shaEmpty core.Hash
	shaB     core.Hash

	snapA   core.ShareSnapshot
	snapB   core.ShareSnapshot
	snapAll core.ShareSnapshot
}

func newFixture() *fixture {
	data := pattern(100 << 10)
	small := []byte("hello rpc")
	empty := []byte{}
	bData := []byte("colB only")

	shaData, shaSmall, shaEmpty, shaB := shaOf(data), shaOf(small), shaOf(empty), shaOf(bData)

	snapA := core.ShareSnapshot{
		Version: "aaaaaaaaaaaaaaaa",
		Collections: []core.Collection{{Name: "colA", Entries: []core.Entry{
			{Path: "dir/data.bin", Sha: shaData, Size: int64(len(data))},
			{Path: "small.bin", Sha: shaSmall, Size: int64(len(small))},
			{Path: "empty.bin", Sha: shaEmpty, Size: 0},
		}}},
	}
	snapB := core.ShareSnapshot{
		Version: "bbbbbbbbbbbbbbbb",
		Collections: []core.Collection{{Name: "colB", Entries: []core.Entry{
			{Path: "b.bin", Sha: shaB, Size: int64(len(bData))},
		}}},
	}
	cols := append(append([]core.Collection{}, snapA.Collections...), snapB.Collections...)
	snapAll := core.ShareSnapshot{Version: "cccccccccccccccc", Collections: cols}

	gate := &fakeGate{tokens: map[string]fakeToken{
		"tokA":       {scope: "colA"},
		"tokB":       {scope: "colB"},
		"tokAll":     {scope: "all"},
		"tokExpired": {scope: "colA", exp: time.Now().Add(-time.Hour)},
	}}
	lib := &fakeLib{snapshots: map[string]core.ShareSnapshot{
		"colA": snapA,
		"colB": snapB,
		"all":  snapAll,
	}}
	store := &fakeStore{
		blobs: map[core.Hash][]byte{
			shaData:  data,
			shaSmall: small,
			shaEmpty: empty,
			shaB:     bData,
		},
		statErr: map[core.Hash]error{},
		openErr: map[core.Hash]error{},
		short:   map[core.Hash]int{},
	}
	srv := rpc.NewServer(rpc.Deps{
		NodeID: "0123456789abcdef0123456789abcdef",
		Proto:  "classic",
		Store:  store,
		Lib:    lib,
		Gate:   gate,
	})
	fx := &fixture{
		gate: gate, lib: lib, store: store, srv: srv,
		data: data, small: small, empty: empty,
		shaData: shaData, shaSmall: shaSmall, shaEmpty: shaEmpty, shaB: shaB,
		snapA: snapA, snapB: snapB, snapAll: snapAll,
	}
	gate.metas = nil
	return fx
}

// startPair 用 memnet 起一对 client/server 会话并在服务端跑 ServeSession。
// 返回的 stop 关闭会话并等 ServeSession 返回（幂等）。
func startPair(t *testing.T, fx *fixture, offerMeta string) (cs, ss net.Session, stop func() error) {
	t.Helper()
	cs, ss = memnet.Pipe("peer-1", "classic", offerMeta)
	done := make(chan error, 1)
	go func() { done <- fx.srv.ServeSession(context.Background(), ss) }()
	var once sync.Once
	var stopErr error
	stop = func() error {
		once.Do(func() {
			_ = cs.Close()
			_ = ss.Close()
			select {
			case stopErr = <-done:
			case <-time.After(3 * time.Second):
				t.Errorf("ServeSession did not return after session close")
			}
		})
		return stopErr
	}
	return cs, ss, stop
}

// ---- raw helpers（绕过 Client 直接发帧） ----

type envResp struct {
	OK   bool         `json:"ok"`
	Code core.ErrCode `json:"code"`
	Msg  string       `json:"msg"`
}

func rawDo(t *testing.T, cs net.Session, req core.Request) (net.Stream, envResp) {
	t.Helper()
	st, err := cs.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	if err := core.WriteMsg(st, req); err != nil {
		t.Fatalf("WriteMsg: %v", err)
	}
	var env envResp
	if err := core.ReadMsg(st, &env); err != nil {
		t.Fatalf("ReadMsg: %v", err)
	}
	return st, env
}

func helloReq(token string) core.Request {
	p, _ := json.Marshal(core.HelloParams{V: core.ProtocolVersion, Caps: []string{"range"}, Token: token})
	return core.Request{V: core.ProtocolVersion, M: "hello", ID: 1, P: p}
}

func mustParam(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return b
}

// ---- tests ----

func TestAllFourMethods(t *testing.T) {
	fx := newFixture()
	const meta = "p2pd/1;proto=classic;auth=abcd"
	cs, _, stop := startPair(t, fx, meta)
	defer func() { _ = stop() }()

	ctx := context.Background()
	cl, err := rpc.Dial(ctx, cs, rpc.ClientOptions{Token: "tokA"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()

	// hello 结果
	node := cl.Node()
	if node.NodeID != "0123456789abcdef0123456789abcdef" || node.Proto != "classic" {
		t.Fatalf("node = %+v", node)
	}
	if len(node.Caps) != 3 || node.Caps[0] != "sha256" || node.Caps[1] != "range" || node.Caps[2] != core.SharePageCaps {
		t.Fatalf("caps = %v, want default [sha256 range %s]", node.Caps, core.SharePageCaps)
	}
	if cl.Scope() != "colA" {
		t.Fatalf("scope = %q, want colA", cl.Scope())
	}
	if got := fx.gate.lastMeta(); got != meta {
		t.Fatalf("gate saw offerMeta %q, want %q", got, meta)
	}

	// share.get
	snap, err := cl.ShareGet(ctx)
	if err != nil {
		t.Fatalf("ShareGet: %v", err)
	}
	if snap.Version != fx.snapA.Version || len(snap.Collections) != 1 || snap.Collections[0].Name != "colA" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if len(snap.Collections[0].Entries) != 3 || snap.Collections[0].Entries[0].Path != "dir/data.bin" {
		t.Fatalf("entries = %+v", snap.Collections[0].Entries)
	}

	// blob.open 全量
	rc, err := cl.BlobOpen(ctx, fx.shaData, 0, 0)
	if err != nil {
		t.Fatalf("BlobOpen full: %v", err)
	}
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if err := rc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !bytes.Equal(got, fx.data) {
		t.Fatalf("full blob mismatch: len=%d want %d", len(got), len(fx.data))
	}

	// blob.open range：off+n 精确片段
	rc, err = cl.BlobOpen(ctx, fx.shaData, 1000, 500)
	if err != nil {
		t.Fatalf("BlobOpen range: %v", err)
	}
	got, err = io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll range: %v", err)
	}
	_ = rc.Close()
	if !bytes.Equal(got, fx.data[1000:1500]) {
		t.Fatalf("range mismatch: len=%d", len(got))
	}

	// blob.open n<=0 = 到末尾
	rc, err = cl.BlobOpen(ctx, fx.shaData, 1000, -1)
	if err != nil {
		t.Fatalf("BlobOpen tail: %v", err)
	}
	got, err = io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll tail: %v", err)
	}
	_ = rc.Close()
	if !bytes.Equal(got, fx.data[1000:]) {
		t.Fatalf("tail mismatch: len=%d want %d", len(got), len(fx.data)-1000)
	}

	// 小 blob
	rc, err = cl.BlobOpen(ctx, fx.shaSmall, 0, 0)
	if err != nil {
		t.Fatalf("BlobOpen small: %v", err)
	}
	got, _ = io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, fx.small) {
		t.Fatalf("small = %q", got)
	}

	// ping
	rtt, err := cl.Ping(ctx)
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if rtt < 0 {
		t.Fatalf("rtt = %v", rtt)
	}

	// Close 后 ServeSession 应随会话关闭返回 nil
	if err := cl.Close(); err != nil {
		t.Fatalf("cl.Close: %v", err)
	}
	if err := stop(); err != nil {
		t.Fatalf("ServeSession returned %v, want nil on session close", err)
	}
}

func TestHelloRequiredBeforeOtherMethods(t *testing.T) {
	fx := newFixture()
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	reqs := []core.Request{
		{V: 1, M: "share.get", ID: 1},
		{V: 1, M: "blob.open", ID: 2, P: mustParam(t, core.BlobOpenParams{Sha: fx.shaData})},
		{V: 1, M: "ping", ID: 3},
		{V: 1, M: "x.unknown.method", ID: 4},
		{V: 1, M: "", ID: 5},
	}
	for i, req := range reqs {
		st, env := rawDo(t, cs, req)
		_ = st.Close()
		if env.OK {
			t.Fatalf("req %d (%q): ok=true before hello", i, req.M)
		}
		if env.Code != core.ErrUnauthorized {
			t.Fatalf("req %d (%q): code=%s, want UNAUTHORIZED", i, req.M, env.Code)
		}
	}

	// 同一会话：hello 之后其它方法可用
	st, env := rawDo(t, cs, helloReq("tokA"))
	_ = st.Close()
	if !env.OK {
		t.Fatalf("hello failed: code=%s msg=%s", env.Code, env.Msg)
	}
	st, env = rawDo(t, cs, core.Request{V: 1, M: "share.get", ID: 6})
	_ = st.Close()
	if !env.OK {
		t.Fatalf("share.get after hello failed: code=%s msg=%s", env.Code, env.Msg)
	}
}

func TestBadTokenVariants(t *testing.T) {
	cases := []struct {
		name  string
		token string
		meta  string
	}{
		{"wrong token", "forged-token", "p2pd/1;proto=classic"},
		{"expired token", "tokExpired", "p2pd/1;proto=classic"},
		{"empty token no psk", "", "p2pd/1;proto=classic"},
		{"empty token forged auth meta, psk off", "", "p2pd/1;proto=classic;auth=deadbeef"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture()
			cs, _, stop := startPair(t, fx, tc.meta)
			defer func() { _ = stop() }()

			cl, err := rpc.Dial(context.Background(), cs, rpc.ClientOptions{Token: tc.token})
			if err == nil {
				_ = cl.Close()
				t.Fatalf("Dial succeeded with %q, want UNAUTHORIZED", tc.token)
			}
			if core.CodeOf(err) != core.ErrUnauthorized {
				t.Fatalf("Dial err = %v (code %s), want UNAUTHORIZED", err, core.CodeOf(err))
			}
			// Dial 失败必须关掉 session（memnet: cs.Done() 关闭）
			select {
			case <-cs.Done():
			case <-time.After(time.Second):
				t.Fatal("Dial failure must close the session")
			}
		})
	}
}

func TestPSKHelloWithoutToken(t *testing.T) {
	fx := newFixture()
	fx.gate.psk = true
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic;auth=abcd")
	defer func() { _ = stop() }()

	cl, err := rpc.Dial(context.Background(), cs, rpc.ClientOptions{})
	if err != nil {
		t.Fatalf("Dial (PSK): %v", err)
	}
	defer cl.Close()
	if cl.Scope() != "all" {
		t.Fatalf("scope = %q, want all", cl.Scope())
	}
	snap, err := cl.ShareGet(context.Background())
	if err != nil {
		t.Fatalf("ShareGet: %v", err)
	}
	if len(snap.Collections) != 2 {
		t.Fatalf("all-scope snapshot has %d collections, want 2", len(snap.Collections))
	}
}

func TestUnauthorizedSHAIsNotFound(t *testing.T) {
	fx := newFixture()
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	ctx := context.Background()
	cl, err := rpc.Dial(ctx, cs, rpc.ClientOptions{Token: "tokA"}) // scope = colA
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()

	// colB 的 sha 存在但不在 colA 的共享清单 → NOT_FOUND（不暴露"存在但无权"）
	if rc, err := cl.BlobOpen(ctx, fx.shaB, 0, 0); err == nil {
		_ = rc.Close()
		t.Fatal("BlobOpen(colB sha) with colA token succeeded, want NOT_FOUND")
	} else if core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("code = %s (%v), want NOT_FOUND", core.CodeOf(err), err)
	}

	// 完全不存在 / 非法格式的 sha → NOT_FOUND（Allows 先判）
	for _, sha := range []core.Hash{shaOf([]byte("never existed")), core.Hash("not-a-sha")} {
		if rc, err := cl.BlobOpen(ctx, sha, 0, 0); err == nil {
			_ = rc.Close()
			t.Fatalf("BlobOpen(%s) succeeded, want NOT_FOUND", sha)
		} else if core.CodeOf(err) != core.ErrNotFound {
			t.Fatalf("BlobOpen(%s) code = %s, want NOT_FOUND", sha, core.CodeOf(err))
		}
	}

	// scope=colB 的 token 拿 colB 的 sha 可以
	cs2, _, stop2 := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop2() }()
	clB, err := rpc.Dial(ctx, cs2, rpc.ClientOptions{Token: "tokB"})
	if err != nil {
		t.Fatalf("Dial tokB: %v", err)
	}
	defer clB.Close()
	rc, err := clB.BlobOpen(ctx, fx.shaB, 0, 0)
	if err != nil {
		t.Fatalf("BlobOpen(colB sha) with colB token: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != "colB only" {
		t.Fatalf("got %q", got)
	}
}

func TestRangeBoundaries(t *testing.T) {
	fx := newFixture()
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	ctx := context.Background()
	cl, err := rpc.Dial(ctx, cs, rpc.ClientOptions{Token: "tokA"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()
	size := int64(len(fx.data))

	// 越界 → RANGE
	for _, off := range []int64{-1, size + 1, math.MaxInt64} {
		if rc, err := cl.BlobOpen(ctx, fx.shaData, off, 0); err == nil {
			_ = rc.Close()
			t.Fatalf("off=%d: succeeded, want RANGE", off)
		} else if core.CodeOf(err) != core.ErrRange {
			t.Fatalf("off=%d: code=%v (%v), want RANGE", off, core.CodeOf(err), err)
		}
	}

	// off == size：合法，n 必须为 0，0 字节数据
	rc, err := cl.BlobOpen(ctx, fx.shaData, size, 0)
	if err != nil {
		t.Fatalf("off==size: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || len(got) != 0 {
		t.Fatalf("off==size: got %d bytes err=%v, want 0/nil", len(got), err)
	}

	// n 超出剩余部分 → clamp 到末尾
	rc, err = cl.BlobOpen(ctx, fx.shaData, size-10, 1<<30)
	if err != nil {
		t.Fatalf("clamp: %v", err)
	}
	got, err = io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, fx.data[size-10:]) {
		t.Fatalf("clamp: got %d bytes err=%v", len(got), err)
	}

	// n = MaxInt64 → 不溢出，clamp 到末尾
	rc, err = cl.BlobOpen(ctx, fx.shaData, 5, math.MaxInt64)
	if err != nil {
		t.Fatalf("max n: %v", err)
	}
	got, err = io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, fx.data[5:]) {
		t.Fatalf("max n: got %d bytes err=%v", len(got), err)
	}

	// 末尾 1 字节
	rc, err = cl.BlobOpen(ctx, fx.shaData, size-1, 1)
	if err != nil {
		t.Fatalf("last byte: %v", err)
	}
	got, err = io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, fx.data[size-1:]) {
		t.Fatalf("last byte: got %x err=%v", got, err)
	}

	// 空 blob：off=0 → 0 字节 ok；off>0 → RANGE
	rc, err = cl.BlobOpen(ctx, fx.shaEmpty, 0, 0)
	if err != nil {
		t.Fatalf("empty blob off=0: %v", err)
	}
	got, err = io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || len(got) != 0 {
		t.Fatalf("empty blob: got %d bytes err=%v", len(got), err)
	}
	if rc, err := cl.BlobOpen(ctx, fx.shaEmpty, 1, 0); err == nil {
		_ = rc.Close()
		t.Fatal("empty blob off=1: succeeded, want RANGE")
	} else if core.CodeOf(err) != core.ErrRange {
		t.Fatalf("empty blob off=1: code=%v, want RANGE", core.CodeOf(err))
	}
}

func TestBlobOpenHeaderOnWire(t *testing.T) {
	fx := newFixture()
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	// hello（raw）
	st, env := rawDo(t, cs, helloReq("tokA"))
	_ = st.Close()
	if !env.OK {
		t.Fatalf("hello: %+v", env)
	}

	// blob.open（raw）核对 header 平铺字段与后续字节
	size := int64(len(fx.data))
	req := core.Request{V: 1, M: "blob.open", ID: 9, P: mustParam(t, core.BlobOpenParams{Sha: fx.shaData, Off: 100, N: 50})}
	st, err := cs.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	if err := core.WriteMsg(st, req); err != nil {
		t.Fatalf("WriteMsg: %v", err)
	}
	var hdr struct {
		OK   bool      `json:"ok"`
		Sha  core.Hash `json:"sha"`
		Size int64     `json:"size"`
		Off  int64     `json:"off"`
		N    int64     `json:"n"`
	}
	if err := core.ReadMsg(st, &hdr); err != nil {
		t.Fatalf("ReadMsg header: %v", err)
	}
	if !hdr.OK || hdr.Sha != fx.shaData || hdr.Size != size || hdr.Off != 100 || hdr.N != 50 {
		t.Fatalf("header = %+v", hdr)
	}
	body := make([]byte, hdr.N)
	if _, err := io.ReadFull(st, body); err != nil {
		t.Fatalf("ReadFull body: %v", err)
	}
	if !bytes.Equal(body, fx.data[100:150]) {
		t.Fatal("body mismatch")
	}
	// 刚好 n 字节后服务端关流
	var one [1]byte
	if _, err := st.Read(one[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("after body: err=%v, want EOF", err)
	}
	_ = st.Close()
}

func TestProtocolErrors(t *testing.T) {
	fx := newFixture()
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	// req.v != 1 → UNSUPPORTED
	st, env := rawDo(t, cs, core.Request{V: 2, M: "ping", ID: 1})
	_ = st.Close()
	if env.OK || env.Code != core.ErrUnsupported {
		t.Fatalf("v=2: %+v, want UNSUPPORTED", env)
	}

	// 非法 JSON 帧 → UNSUPPORTED
	st, err := cs.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	payload := []byte("{not json")
	var lb [4]byte
	binary.BigEndian.PutUint32(lb[:], uint32(len(payload)))
	if _, err := st.Write(lb[:]); err != nil {
		t.Fatalf("write len: %v", err)
	}
	if _, err := st.Write(payload); err != nil {
		t.Fatalf("write payload: %v", err)
	}
	if err := core.ReadMsg(st, &env); err != nil {
		t.Fatalf("ReadMsg bad-json response: %v", err)
	}
	_ = st.Close()
	if env.OK || env.Code != core.ErrUnsupported {
		t.Fatalf("bad json: %+v, want UNSUPPORTED", env)
	}

	// hello 的 p.v 不匹配 → UNSUPPORTED
	badHello := helloReq("tokA")
	badHello.P = mustParam(t, core.HelloParams{V: 2, Token: "tokA"})
	st, env = rawDo(t, cs, badHello)
	_ = st.Close()
	if env.OK || env.Code != core.ErrUnsupported {
		t.Fatalf("hello v=2: %+v, want UNSUPPORTED", env)
	}

	// 正牌 hello
	st, env = rawDo(t, cs, helloReq("tokA"))
	_ = st.Close()
	if !env.OK {
		t.Fatalf("hello: %+v", env)
	}

	// 重复 hello → BAD_REQUEST
	st, env = rawDo(t, cs, helloReq("tokA"))
	_ = st.Close()
	if env.OK || env.Code != core.ErrBadRequest {
		t.Fatalf("duplicate hello: %+v, want BAD_REQUEST", env)
	}

	// 未知方法 → UNSUPPORTED
	st, env = rawDo(t, cs, core.Request{V: 1, M: "x.unknown", ID: 2})
	_ = st.Close()
	if env.OK || env.Code != core.ErrUnsupported {
		t.Fatalf("unknown method: %+v, want UNSUPPORTED", env)
	}

	// 坏 params（不是对象）→ BAD_REQUEST
	st, env = rawDo(t, cs, core.Request{V: 1, M: "blob.open", ID: 3, P: json.RawMessage(`"oops"`)})
	_ = st.Close()
	if env.OK || env.Code != core.ErrBadRequest {
		t.Fatalf("bad blob.open params: %+v, want BAD_REQUEST", env)
	}
	st, env = rawDo(t, cs, core.Request{V: 1, M: "hello", ID: 4, P: json.RawMessage(`"oops"`)})
	_ = st.Close()
	if env.OK || env.Code != core.ErrBadRequest {
		t.Fatalf("bad hello params: %+v, want BAD_REQUEST", env)
	}
}

func TestTruncatedStreamGivesErrUnexpectedEOF(t *testing.T) {
	fx := newFixture()
	fx.store.short[fx.shaData] = 100 // 服务端只吐出 100 字节就关流
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	ctx := context.Background()
	cl, err := rpc.Dial(ctx, cs, rpc.ClientOptions{Token: "tokA"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()

	rc, err := cl.BlobOpen(ctx, fx.shaData, 0, 0) // header.N == 完整大小
	if err != nil {
		t.Fatalf("BlobOpen: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("ReadAll err = %v, want io.ErrUnexpectedEOF", err)
	}
	if len(got) != 100 {
		t.Fatalf("got %d bytes, want 100", len(got))
	}
}

func TestBlobOpenCloseCancelsStream(t *testing.T) {
	fx := newFixture()
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	ctx := context.Background()
	cl, err := rpc.Dial(ctx, cs, rpc.ClientOptions{Token: "tokA"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()

	rc, err := cl.BlobOpen(ctx, fx.shaData, 0, 0)
	if err != nil {
		t.Fatalf("BlobOpen: %v", err)
	}
	buf := make([]byte, 10)
	if _, err := io.ReadFull(rc, buf); err != nil {
		t.Fatalf("ReadFull: %v", err)
	}
	if !bytes.Equal(buf, fx.data[:10]) {
		t.Fatalf("prefix mismatch: %x", buf)
	}
	if err := rc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := rc.Read(buf); err == nil {
		t.Fatal("Read after Close must fail")
	}
	// 二次 Close 是 no-op
	if err := rc.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	// 会话不受影响：还能继续调用
	if _, err := cl.Ping(ctx); err != nil {
		t.Fatalf("Ping after stream cancel: %v", err)
	}
}

func TestContextCancelAbortsOpenStream(t *testing.T) {
	fx := newFixture()
	fx.store.short[fx.shaData] = -1 // 不截断
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	cl, err := rpc.Dial(context.Background(), cs, rpc.ClientOptions{Token: "tokA"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()

	// 用已取消的 ctx 调 BlobOpen → 立刻失败，不挂住
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if rc, err := cl.BlobOpen(cctx, fx.shaData, 0, 0); err == nil {
		_ = rc.Close()
		t.Fatal("BlobOpen with canceled ctx succeeded")
	}
}

func TestConcurrentStreams(t *testing.T) {
	fx := newFixture()
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	ctx := context.Background()
	cl, err := rpc.Dial(ctx, cs, rpc.ClientOptions{Token: "tokA"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers*3)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			snap, err := cl.ShareGet(ctx)
			if err != nil {
				errs <- err
				return
			}
			if snap.Version != fx.snapA.Version {
				errs <- errors.New("snapshot version mismatch")
				return
			}
			off := int64(i * 100)
			rc, err := cl.BlobOpen(ctx, fx.shaData, off, 4096)
			if err != nil {
				errs <- err
				return
			}
			got, rerr := io.ReadAll(rc)
			_ = rc.Close()
			if rerr != nil || !bytes.Equal(got, fx.data[off:off+4096]) {
				errs <- errors.New("blob range mismatch")
				return
			}
			if _, err := cl.Ping(ctx); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent call: %v", err)
	}
}

// TestTransferPeerSourceIntegration 是 in-proc 联调：rpc client → transfer.PeerSource → Manager.Save。
func TestTransferPeerSourceIntegration(t *testing.T) {
	fx := newFixture()
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	ctx := context.Background()
	cl, err := rpc.Dial(ctx, cs, rpc.ClientOptions{Token: "tokA"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()

	// FindEntry → Manager.Save(PeerSource)
	snap, err := cl.ShareGet(ctx)
	if err != nil {
		t.Fatalf("ShareGet: %v", err)
	}
	entry, err := transfer.FindEntry(snap, "colA/dir/data.bin")
	if err != nil {
		t.Fatalf("FindEntry: %v", err)
	}
	if entry.Sha != fx.shaData || entry.Size != int64(len(fx.data)) {
		t.Fatalf("entry = %+v", entry)
	}

	// 本地源（空 store，永远 NOT_FOUND）先失败，回退到 PeerSource
	local := &emptyLocalStore{}
	mgr := transfer.NewManager(transfer.Options{
		Sources: []transfer.Source{
			transfer.LocalSource{Store: local},
			transfer.PeerSource{Client: cl},
		},
	})

	dst := t.TempDir() + "/downloaded.bin"
	id, err := mgr.Save(ctx, "colA/dir/data.bin", entry, dst)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	job, err := mgr.Wait(ctx, id)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if job.State != transfer.StateDone {
		t.Fatalf("job state=%q err=%q", job.State, job.Err)
	}
	got, err := readFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if !bytes.Equal(got, fx.data) {
		t.Fatalf("downloaded bytes mismatch: len=%d want %d", len(got), len(fx.data))
	}
	if local.Calls() == 0 {
		t.Fatal("local source was never tried")
	}
}

// TestTransferResumeThroughPeerSource：预置半截 .part，经 PeerSource 续传。
func TestTransferResumeThroughPeerSource(t *testing.T) {
	fx := newFixture()
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	ctx := context.Background()
	cl, err := rpc.Dial(ctx, cs, rpc.ClientOptions{Token: "tokA"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()

	mgr := transfer.NewManager(transfer.Options{Sources: []transfer.Source{transfer.PeerSource{Client: cl}}})
	dst := t.TempDir() + "/resume.bin"
	const half = 40 << 10
	if err := writeFile(dst+".part", fx.data[:half]); err != nil {
		t.Fatalf("seed .part: %v", err)
	}
	entry := core.Entry{Path: "dir/data.bin", Sha: fx.shaData, Size: int64(len(fx.data))}
	id, err := mgr.Save(ctx, "colA/dir/data.bin", entry, dst)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	job, err := mgr.Wait(ctx, id)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if job.State != transfer.StateDone {
		t.Fatalf("job state=%q err=%q", job.State, job.Err)
	}
	got, err := readFile(dst)
	if err != nil || !bytes.Equal(got, fx.data) {
		t.Fatalf("resumed file mismatch: err=%v len=%d", err, len(got))
	}
}

// emptyLocalStore 模拟本地还没有该 blob 的 LocalSource.Store。
type emptyLocalStore struct {
	mu    sync.Mutex
	calls int
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func writeFile(path string, b []byte) error {
	return os.WriteFile(path, b, 0o644)
}

func (s *emptyLocalStore) Open(sha core.Hash, off, n int64) (io.ReadCloser, error) {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	return nil, core.E(core.ErrNotFound, "not in local store")
}

func (s *emptyLocalStore) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func TestDialExpectedNodeID(t *testing.T) {
	t.Run("match", func(t *testing.T) {
		fx := newFixture()
		cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
		defer func() { _ = stop() }()

		cl, err := rpc.Dial(context.Background(), cs, rpc.ClientOptions{
			Token:          "tokA",
			ExpectedNodeID: "0123456789abcdef0123456789abcdef",
		})
		if err != nil {
			t.Fatalf("Dial with matching ExpectedNodeID failed: %v", err)
		}
		defer cl.Close()
		if cl.Peer().NodeID != "0123456789abcdef0123456789abcdef" {
			t.Fatalf("Peer().NodeID = %q", cl.Peer().NodeID)
		}
	})

	t.Run("mismatch", func(t *testing.T) {
		fx := newFixture()
		cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
		defer func() { _ = stop() }()

		cl, err := rpc.Dial(context.Background(), cs, rpc.ClientOptions{
			Token:          "tokA",
			ExpectedNodeID: "ffffffffffffffffffffffffffffffff",
		})
		if err == nil {
			_ = cl.Close()
			t.Fatal("Dial succeeded despite mismatched ExpectedNodeID")
		}
		if core.CodeOf(err) != core.ErrUnauthorized {
			t.Fatalf("err code = %q (%v), want UNAUTHORIZED", core.CodeOf(err), err)
		}
		select {
		case <-cs.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("underlying session was not closed after ExpectedNodeID mismatch")
		}
	})
}
