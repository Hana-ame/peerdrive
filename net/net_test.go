package net

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	stdnet "net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// ---- 内存 frameSink（给 mux 单测用，不碰 WebRTC）----

type memSink struct {
	out    chan []byte
	in     chan []byte
	closed chan struct{}
	once   *sync.Once
	peer   *memSink
}

// newMemSinkPair 返回一对互通的 sink：a.sendFrame → b.recv()，反之亦然；任一端 close 两端都视为关闭。
func newMemSinkPair() (a, b *memSink) {
	ab := make(chan []byte, 1024)
	ba := make(chan []byte, 1024)
	closed := make(chan struct{})
	once := &sync.Once{}
	a = &memSink{out: ab, in: ba, closed: closed, once: once}
	b = &memSink{out: ba, in: ab, closed: closed, once: once}
	a.peer = b
	b.peer = a
	return a, b
}

func (s *memSink) sendFrame(typ byte, id uint32, payload []byte) error {
	select {
	case <-s.closed:
		return stdnet.ErrClosed
	default:
	}
	select {
	case s.out <- packFrame(typ, id, payload):
		return nil
	case <-s.closed:
		return stdnet.ErrClosed
	}
}

func (s *memSink) recv() <-chan []byte   { return s.in }
func (s *memSink) done() <-chan struct{} { return s.closed }
func (s *memSink) close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func pattern(seed, n int) []byte {
	b := make([]byte, n)
	x := uint32(seed)*2654435761 + 1
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = byte(x >> 24)
	}
	return b
}

// ---- 9 字节帧 ----

func TestPackParseFrame(t *testing.T) {
	frame := packFrame(frameData, 0x01020304, []byte("abc"))
	if len(frame) != classicFrameHeaderSize+3 {
		t.Fatalf("len = %d", len(frame))
	}
	typ, id, payload, ok := parseFrame(frame)
	if !ok || typ != frameData || id != 0x01020304 || string(payload) != "abc" {
		t.Fatalf("parse = (%d, %d, %q, %v)", typ, id, payload, ok)
	}
	if _, _, _, ok := parseFrame(frame[:5]); ok {
		t.Fatalf("short frame should not parse")
	}
	bad := packFrame(frameData, 1, []byte("abc"))
	bad[8] = 99 // len 字段与真实长度不符
	if _, _, _, ok := parseFrame(bad); ok {
		t.Fatalf("length-mismatch frame should not parse")
	}
}

// ---- OFFER metadata / authorize ----

func TestOfferMetadata(t *testing.T) {
	meta := offerMetadata("quic", "s3cret")
	if !strings.HasPrefix(meta, "p2pd/1;proto=quic;auth=") {
		t.Fatalf("meta = %q", meta)
	}
	if n := len(offerAuth("s3cret")); n != 32 {
		t.Fatalf("offerAuth len = %d, want 32", n)
	}
	if got := protoFromMeta(meta); got != "quic" {
		t.Fatalf("protoFromMeta = %q", got)
	}
	if got := protoFromMeta(offerMetadata("classic", "")); got != "classic" {
		t.Fatalf("protoFromMeta(classic) = %q", got)
	}
	for _, bad := range []string{"", "p2pd/2;proto=quic", "p2pd/1;proto=bogus", "p2pd/1;proto", "p2pd/1"} {
		if got := protoFromMeta(bad); got != "" {
			t.Fatalf("protoFromMeta(%q) = %q, want empty", bad, got)
		}
	}

	l := &Link{cfg: Config{Secret: "s3cret"}}
	if err := l.authorize(meta); err != nil {
		t.Fatalf("authorize valid meta: %v", err)
	}
	if err := l.authorize(offerMetadata("quic", "other")); err == nil {
		t.Fatalf("authorize accepted wrong secret")
	}
	if err := l.authorize("p2pd/1;proto=quic"); err == nil {
		t.Fatalf("authorize accepted missing auth")
	}
	if err := l.authorize("garbage"); err == nil {
		t.Fatalf("authorize accepted malformed meta")
	}

	open := &Link{cfg: Config{}}
	if err := open.authorize("p2pd/1;proto=quic"); err != nil {
		t.Fatalf("secret-less link rejected unauthenticated offer: %v", err)
	}

	called := 0
	injected := &Link{cfg: Config{Authorize: func(string) error {
		called++
		return errors.New("nope")
	}}}
	if err := injected.authorize(meta); err == nil || called != 1 {
		t.Fatalf("injected Authorize not used: err=%v called=%d", err, called)
	}
}

// ---- classic mux（内存 sink）----

func TestClassicMuxStreams(t *testing.T) {
	a, b := newMemSinkPair()
	sa := newClassicSession("peerB", "metaB", a, true, nil)
	defer func() { _ = sa.Close() }()
	sb := newClassicSession("peerA", "metaA", b, false, nil)
	defer func() { _ = sb.Close() }()

	if !sa.initiator || sb.initiator {
		t.Fatalf("initiator flags wrong")
	}

	as := make([]Stream, 2)
	for i := range as {
		st, err := sa.OpenStream(context.Background())
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		as[i] = st
	}
	bs := make([]Stream, 2)
	for i := range bs {
		st, err := sb.AcceptStream()
		if err != nil {
			t.Fatalf("accept %d: %v", i, err)
		}
		bs[i] = st
	}

	const size = 512 << 10
	var wg sync.WaitGroup
	errc := make(chan error, 16)
	for i := 0; i < 2; i++ {
		i := i
		wg.Add(4)
		go func() {
			defer wg.Done()
			if _, err := as[i].Write(pattern(i, size)); err != nil {
				errc <- fmt.Errorf("A write %d: %w", i, err)
			}
		}()
		go func() {
			defer wg.Done()
			buf := make([]byte, size)
			_ = bs[i].SetReadDeadline(time.Now().Add(20 * time.Second))
			if _, err := io.ReadFull(bs[i], buf); err != nil {
				errc <- fmt.Errorf("B read %d: %w", i, err)
				return
			}
			if !bytes.Equal(buf, pattern(i, size)) {
				errc <- fmt.Errorf("B read %d: data mismatch", i)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := bs[i].Write(pattern(i+7, size)); err != nil {
				errc <- fmt.Errorf("B write %d: %w", i, err)
			}
		}()
		go func() {
			defer wg.Done()
			buf := make([]byte, size)
			_ = as[i].SetReadDeadline(time.Now().Add(20 * time.Second))
			if _, err := io.ReadFull(as[i], buf); err != nil {
				errc <- fmt.Errorf("A read %d: %w", i, err)
				return
			}
			if !bytes.Equal(buf, pattern(i+7, size)) {
				errc <- fmt.Errorf("A read %d: data mismatch", i)
			}
		}()
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		if err != nil {
			t.Fatal(err)
		}
	}

	// stream id 分配：发起方奇数、接收方偶数（与 web/sdk mux.js 约定一致）
	if st := as[0].(*classicStream); st.id != 1 {
		t.Fatalf("first dialer stream id = %d, want 1", st.id)
	}
	if st := bs[0].(*classicStream); st.id != 1 {
		t.Fatalf("accepted stream id = %d, want 1", st.id)
	}
	if st, err := sb.OpenStream(context.Background()); err != nil {
		t.Fatalf("B open: %v", err)
	} else if got := st.(*classicStream).id; got != 2 {
		t.Fatalf("first listener-opened stream id = %d, want 2", got)
	}
}

func TestClassicHalfClose(t *testing.T) {
	a, b := newMemSinkPair()
	sa := newClassicSession("peerB", "", a, true, nil)
	defer func() { _ = sa.Close() }()
	sb := newClassicSession("peerA", "", b, false, nil)
	defer func() { _ = sb.Close() }()

	stA, err := sa.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	stB, err := sb.AcceptStream()
	if err != nil {
		t.Fatalf("accept: %v", err)
	}

	if _, err := stA.Write([]byte("hello")); err != nil {
		t.Fatalf("A write: %v", err)
	}
	if err := stA.Close(); err != nil {
		t.Fatalf("A close: %v", err)
	}
	got, err := io.ReadAll(stB)
	if err != nil {
		t.Fatalf("B read: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("B got %q", got)
	}
	if _, err := stB.Write([]byte("bye")); err != nil {
		t.Fatalf("B write after A half-close: %v", err)
	}
	if err := stB.Close(); err != nil {
		t.Fatalf("B close: %v", err)
	}
	got2, err := io.ReadAll(stA)
	if err != nil {
		t.Fatalf("A read: %v", err)
	}
	if string(got2) != "bye" {
		t.Fatalf("A got %q", got2)
	}
}

func TestClassicReset(t *testing.T) {
	a, b := newMemSinkPair()
	sa := newClassicSession("peerB", "", a, true, nil)
	defer func() { _ = sa.Close() }()
	sb := newClassicSession("peerA", "", b, false, nil)
	defer func() { _ = sb.Close() }()

	stA, err := sa.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	stB, err := sb.AcceptStream()
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	_ = stB
	// B 侧对 stream id=1（dialer 第一条流）发 RESET
	if err := b.sendFrame(frameReset, 1, nil); err != nil {
		t.Fatalf("send reset: %v", err)
	}
	_ = stA.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := stA.Read(make([]byte, 8)); err == nil {
		t.Fatalf("expected read error after RESET")
	}
}

// ---- 假的 PeerJS 兼容信令服务（只在测试里用，产品不建 signalserver）----

type fakeBroker struct {
	srv   *httptest.Server
	mu    sync.Mutex
	peers map[string]*fakePeer
}

type fakePeer struct {
	id string
	ws *websocket.Conn
	mu sync.Mutex
}

func (p *fakePeer) write(m pjMessage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ws.WriteJSON(m)
}

func newFakeBroker(t *testing.T) *fakeBroker {
	t.Helper()
	b := &fakeBroker{peers: make(map[string]*fakePeer)}
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		if id == "" {
			id = "auto-" + randHex(4)
		}
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		p := &fakePeer{id: id, ws: ws}
		b.mu.Lock()
		_, exists := b.peers[id]
		if !exists {
			b.peers[id] = p
		}
		b.mu.Unlock()
		if exists {
			_ = p.write(pjMessage{Type: pjIDTaken})
			_ = ws.Close()
			return
		}
		defer func() {
			b.mu.Lock()
			if b.peers[id] == p {
				delete(b.peers, id)
			}
			b.mu.Unlock()
			_ = ws.Close()
		}()
		if err := p.write(pjMessage{Type: pjOpen}); err != nil {
			return
		}
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			var m pjMessage
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			switch m.Type {
			case pjHeartbeat:
				_ = p.write(pjMessage{Type: pjHeartbeat})
			case pjOffer, pjAnswer, pjCandidate, pjLeave:
				b.mu.Lock()
				dst := b.peers[m.Dst]
				b.mu.Unlock()
				if dst == nil {
					continue
				}
				_ = dst.write(pjMessage{Type: m.Type, Src: id, Payload: m.Payload})
			}
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *fakeBroker) url() string {
	return "ws" + strings.TrimPrefix(b.srv.URL, "http")
}

// waitPeer 等 peer 完成信令注册，避免 dialer 的 OFFER 早于 listener 连上 broker 被丢弃。
func (b *fakeBroker) waitPeer(t *testing.T, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		_, ok := b.peers[id]
		b.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fakeBroker: peer %s did not register", id)
}

func newTestLink(t *testing.T, cfg Config) *Link {
	t.Helper()
	if cfg.STUN == nil {
		cfg.STUN = []string{} // 合约测试不依赖外网 STUN
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:0"
	}
	if cfg.Logger == nil {
		// 失败时 go test 会把 stderr 一起打出来，便于在 CI 日志里定位握手卡在哪一步。
		cfg.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	l, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// ---- 合约测试：本机两个 Link，经典 + quic（+ hy2，除非 -short）各开 2 条流并发收发 1 MiB ----

func TestLinkContract(t *testing.T) {
	broker := newFakeBroker(t)
	protos := []string{"classic", "quic"}
	if !testing.Short() {
		protos = append(protos, "hy2")
	}
	for _, proto := range protos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			runLinkContract(t, broker, proto)
		})
	}
}

func runLinkContract(t *testing.T, broker *fakeBroker, proto string) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	const secret = "contract-secret"
	listener := newTestLink(t, Config{
		PeerID:           "listener-" + proto + "-" + randHex(3),
		Secret:           secret,
		Signal:           broker.url(),
		Proto:            proto,
		DisableBroadcast: true,
	})
	dialer := newTestLink(t, Config{
		PeerID:           "dialer-" + proto + "-" + randHex(3),
		Secret:           secret,
		Signal:           broker.url(),
		Proto:            proto,
		DisableBroadcast: true,
	})
	go func() { _ = listener.Start(ctx) }()
	broker.waitPeer(t, listener.cfg.PeerID)

	accepted := make(chan Session, 1)
	acceptErr := make(chan error, 1)
	go func() {
		s, err := listener.Accept(ctx)
		if err != nil {
			acceptErr <- err
			return
		}
		accepted <- s
	}()

	ds, err := dialer.Dial(ctx, listener.cfg.PeerID, DialOptions{})
	if err != nil {
		t.Fatalf("dial (%s): %v", proto, err)
	}
	defer func() { _ = ds.Close() }()
	if got := ds.Proto(); got != proto {
		t.Fatalf("dialer session proto = %q, want %q", got, proto)
	}
	if got := ds.PeerID(); got != listener.cfg.PeerID {
		t.Fatalf("dialer session peer = %q, want %q", got, listener.cfg.PeerID)
	}

	var ls Session
	select {
	case ls = <-accepted:
	case err := <-acceptErr:
		t.Fatalf("accept: %v", err)
	case <-ctx.Done():
		t.Fatalf("accept timed out")
	}
	defer func() { _ = ls.Close() }()
	if got := ls.PeerID(); got != dialer.cfg.PeerID {
		t.Fatalf("listener session peer = %q, want %q", got, dialer.cfg.PeerID)
	}
	meta := ls.OfferMeta()
	if !strings.HasPrefix(meta, "p2pd/1;proto="+proto) || !strings.Contains(meta, "auth=") {
		t.Fatalf("listener OfferMeta = %q", meta)
	}
	if got := ls.Proto(); got != proto {
		t.Fatalf("listener session proto = %q, want %q", got, proto)
	}

	const (
		nStreams = 2
		size     = 1 << 20
	)
	var wg sync.WaitGroup
	errc := make(chan error, nStreams*4)
	readFull := func(st Stream, want []byte, tag string) {
		buf := make([]byte, len(want))
		_ = st.SetReadDeadline(time.Now().Add(45 * time.Second))
		if _, err := io.ReadFull(st, buf); err != nil {
			errc <- fmt.Errorf("%s: %w", tag, err)
			return
		}
		if !bytes.Equal(buf, want) {
			errc <- fmt.Errorf("%s: data mismatch", tag)
		}
	}

	dstreams := make([]Stream, nStreams)
	openCtx, openCancel := context.WithTimeout(ctx, 20*time.Second)
	defer openCancel()
	for i := 0; i < nStreams; i++ {
		st, err := ds.OpenStream(openCtx)
		if err != nil {
			t.Fatalf("open stream %d: %v", i, err)
		}
		dstreams[i] = st
	}
	// 流的到达顺序不保证与 OpenStream 顺序一致（各流独立交付，流还是懒打开的），
	// 所以每条流自带 1 字节编号：dialer i 先写 [i] + pattern(i)，listener 读号 → 校验
	// pattern(i) → 回写 pattern(i+10)，dialer i 再读回 pattern(i+10)。
	// QUIC 流要等首字节到达对端 AcceptStream 才看得到，所以 dialer 的写必须先起跑。
	for i := 0; i < nStreams; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = dstreams[i].SetWriteDeadline(time.Now().Add(45 * time.Second))
			payload := append([]byte{byte(i)}, pattern(i, size)...)
			if _, err := dstreams[i].Write(payload); err != nil {
				errc <- fmt.Errorf("d%d write: %w", i, err)
			}
		}()
	}

	lstreams := make([]Stream, nStreams)
	for i := 0; i < nStreams; i++ {
		st, err := ls.AcceptStream()
		if err != nil {
			t.Fatalf("accept stream %d: %v", i, err)
		}
		lstreams[i] = st
	}
	for _, st := range dstreams {
		st := st
		defer func() { _ = st.Close() }()
	}
	for _, st := range lstreams {
		st := st
		defer func() { _ = st.Close() }()
	}

	for _, st := range lstreams {
		st := st
		wg.Add(1)
		go func() {
			defer wg.Done()
			var hdr [1]byte
			_ = st.SetReadDeadline(time.Now().Add(45 * time.Second))
			if _, err := io.ReadFull(st, hdr[:]); err != nil {
				errc <- fmt.Errorf("l read tag: %w", err)
				return
			}
			i := int(hdr[0])
			if i < 0 || i >= nStreams {
				errc <- fmt.Errorf("l read tag: bad stream tag %d", i)
				return
			}
			buf := make([]byte, size)
			if _, err := io.ReadFull(st, buf); err != nil {
				errc <- fmt.Errorf("l%d read: %w", i, err)
				return
			}
			if !bytes.Equal(buf, pattern(i, size)) {
				errc <- fmt.Errorf("l%d read: data mismatch", i)
				return
			}
			_ = st.SetWriteDeadline(time.Now().Add(45 * time.Second))
			if _, err := st.Write(pattern(i+10, size)); err != nil {
				errc <- fmt.Errorf("l%d write: %w", i, err)
			}
		}()
	}
	for i := 0; i < nStreams; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			readFull(dstreams[i], pattern(i+10, size), fmt.Sprintf("d%d read", i))
		}()
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		if err != nil {
			t.Fatalf("stream io: %v", err)
		}
	}
}

// ---- 合约测试：proto 不一致必须拒 ----

func TestLinkProtoMismatch(t *testing.T) {
	broker := newFakeBroker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	listener := newTestLink(t, Config{
		PeerID: "mm-l-" + randHex(3),
		Secret: "mm-secret",
		Signal: broker.url(),
		Proto:  "quic",
	})
	dialer := newTestLink(t, Config{
		PeerID: "mm-d-" + randHex(3),
		Secret: "mm-secret",
		Signal: broker.url(),
		Proto:  "hy2",
	})
	go func() { _ = listener.Start(ctx) }()
	broker.waitPeer(t, listener.cfg.PeerID)

	_, err := dialer.Dial(ctx, listener.cfg.PeerID, DialOptions{Timeout: 15 * time.Second})
	if err == nil {
		t.Fatalf("expected proto mismatch rejection, got nil")
	}
	t.Logf("dial rejected: %v", err)

	actx, acancel := context.WithTimeout(ctx, 2*time.Second)
	defer acancel()
	if s, aerr := listener.Accept(actx); aerr == nil {
		_ = s.Close()
		t.Fatalf("listener accepted a session despite proto mismatch")
	}
}

// ---- 合约测试：错 secret 必被 LEAVE 拒（没有 ICE 流量，且要快）----

func TestLinkWrongSecret(t *testing.T) {
	broker := newFakeBroker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	listener := newTestLink(t, Config{
		PeerID: "ws-l-" + randHex(3),
		Secret: "right-secret",
		Signal: broker.url(),
		Proto:  "classic",
	})
	dialer := newTestLink(t, Config{
		PeerID: "ws-d-" + randHex(3),
		Secret: "wrong-secret",
		Signal: broker.url(),
		Proto:  "classic",
	})
	go func() { _ = listener.Start(ctx) }()
	broker.waitPeer(t, listener.cfg.PeerID)

	start := time.Now()
	_, err := dialer.Dial(ctx, listener.cfg.PeerID, DialOptions{Timeout: 15 * time.Second})
	if err == nil {
		t.Fatalf("expected wrong secret rejection, got nil")
	}
	if d := time.Since(start); d > 8*time.Second {
		t.Fatalf("rejection took %v, want fast LEAVE", d)
	}
	t.Logf("dial rejected in %v: %v", time.Since(start), err)

	actx, acancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer acancel()
	if s, aerr := listener.Accept(actx); aerr == nil {
		_ = s.Close()
		t.Fatalf("listener accepted a session with wrong secret")
	}
}

// ---- 合约测试：Direct（免信令直连，quic）----

func TestLinkDirectQuic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const secret = "direct-secret"
	listener := newTestLink(t, Config{
		PeerID: "direct-" + randHex(3),
		Secret: secret,
		Proto:  "quic",
	})
	go func() { _ = listener.Start(ctx) }()

	var addr string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if addr = listener.Addr(); addr != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if addr == "" {
		t.Fatalf("listener Addr() stayed empty")
	}

	accepted := make(chan Session, 1)
	go func() {
		s, err := listener.Accept(ctx)
		if err == nil {
			accepted <- s
		}
	}()

	dialer := newTestLink(t, Config{
		PeerID: "direct-d-" + randHex(3),
		Secret: secret,
		Proto:  "quic",
	})
	ds, err := dialer.Dial(ctx, "", DialOptions{Direct: addr, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("direct dial %s: %v", addr, err)
	}
	defer func() { _ = ds.Close() }()
	if ds.Proto() != "quic" {
		t.Fatalf("direct session proto = %q", ds.Proto())
	}

	var ls Session
	select {
	case ls = <-accepted:
	case <-ctx.Done():
		t.Fatalf("direct accept timed out")
	}
	defer func() { _ = ls.Close() }()

	st, err := ds.OpenStream(ctx)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	go func() {
		_, _ = st.Write([]byte("ping"))
	}()
	st2, err := ls.AcceptStream()
	if err != nil {
		t.Fatalf("accept stream: %v", err)
	}
	buf := make([]byte, 4)
	_ = st2.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(st2, buf); err != nil {
		t.Fatalf("direct stream read: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("direct stream got %q", buf)
	}
}
