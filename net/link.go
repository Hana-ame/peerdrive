// link.go：net.Link 的实现——PeerJS 兼容 WS 信令 + WebRTC(ctl DataChannel) + pion/ice 打洞 +
// quic / hy2 / classic 三种承载的会话建立与生命周期。不含任何网盘语义（准入只认注入的 Authorize）。
//
// 会话建立（spec docs/spec/modules.md §3）：
//  1. dialer 连信令（/peerjs?key=peerjs&id=<PeerID>&token=<rand>），等 OPEN；
//  2. dialer 发 OFFER{dst, payload:{type:"data", connectionId, metadata:"p2pd/1;proto=<p>;auth=<hex>"}}；
//     auth = hex(HMAC-SHA256(secret, "p2pdrive/offer/v1"))[:32]（secret 为空则不带 auth=）；
//  3. listener 收到 OFFER：Authorize(meta) 失败 → 回 LEAVE、不建 PC、不打洞；通过 → 建 PC、回 ANSWER、交换 CANDIDATE；
//     dialer 在 createOffer 前 CreateDataChannel("ctl")（DataChannel 只能发起方建）；
//  4. ctl 打开后双方交换 init{proto, bandwidth, ufrag, pwd} 与 cand；proto 不一致（或 OFFER metadata 与 ctl 不一致）→ 拒；
//  5. proto=classic：ctl 直接当字节管，上 mux.go 的 9 字节帧多路复用；
//     proto=quic/hy2：各自起 pion/ice Agent 打洞 → icePacketConn → quic-go / hysteria core v2；
//  6. Session 就绪。
package net

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	stdnet "net"
	"strconv"
	"strings"
	"sync"
	"time"

	hyServer "github.com/apernet/hysteria/core/v2/server"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
	quic "github.com/quic-go/quic-go"
)

const (
	offerMetaPrefix      = "p2pd/1"
	offerAuthMessage     = "p2pdrive/offer/v1"
	defaultProto         = "quic"
	defaultMaxPeers      = 16
	defaultBandwidth     = 50 // Mbps（hy2 Brutal）
	defaultDialTimeout   = 20 * time.Second
	handshakeTimeout     = 20 * time.Second
	dialSignalTimeout    = 15 * time.Second
	directHeadStart      = 400 * time.Millisecond
	directAttemptTimeout = 4 * time.Second
)

// Link 是一个节点在 net 层的全部状态：信令连接、待接收会话队列、活动会话、准入与直连监听。
type Link struct {
	cfg      Config
	proto    string
	bw       int
	stuns    []string
	sigURLs  []string
	maxPeers int
	log      *slog.Logger

	ctx       context.Context
	cancel    context.CancelFunc
	closing   chan struct{}
	closeOnce sync.Once
	startOnce sync.Once

	sigDialMu sync.Mutex

	mu       sync.Mutex
	sc       *signalingClient
	closed   bool
	sessions map[Session]struct{}
	dials    map[string]*rtcEntry // dialer 侧进行中的拨号，按 connectionId
	offers   map[string]*rtcEntry // listener 侧进行中的 OFFER，按 src+"\x00"+connectionId
	direct   *directListener

	inbox chan Session
	sem   chan struct{}

	certOnce sync.Once
	cert     tls.Certificate
	certErr  error

	addrMu sync.Mutex
	addrs  []string
	dPort  int
}

// directListener 是 Config.ListenAddr 上的免信令直连 UDP 监听（quic / hy2）。
type directListener struct {
	udp *stdnet.UDPConn
	tr  *quic.Transport
	ln  *quic.Listener
}

// New 构造 Link；不启动任何 goroutine（Start 才起信令/直连/网络变化监听）。
// Proto 空 = "quic"；MaxPeers<=0 = 16；Bandwidth<=0 = 50；STUN 为 nil = 公共 STUN 列表（空切片 []string{} = 不用 STUN）。
func New(cfg Config) (*Link, error) {
	proto := strings.ToLower(strings.TrimSpace(cfg.Proto))
	if proto == "" {
		proto = defaultProto
	}
	if !validProto(proto) {
		return nil, fmt.Errorf("net: invalid proto %q (want quic|hy2|classic)", cfg.Proto)
	}
	if cfg.Cert == nil {
		// 没注入节点证书 → 生成临时 Ed25519 身份；信令 id 必须等于该身份的 nodeID，
		// 否则对端按 nodeID 校验证书时会拒绝（测试与一次性拨号端走这条路）。
		cert, id, err := generateNodeCert()
		if err != nil {
			return nil, err
		}
		cfg.Cert = &cert
		cfg.PeerID = id
	}
	maxPeers := cfg.MaxPeers
	if maxPeers <= 0 {
		maxPeers = defaultMaxPeers
	}
	bw := cfg.Bandwidth
	if bw <= 0 {
		bw = defaultBandwidth
	}
	stuns := cfg.STUN
	if stuns == nil {
		stuns = splitList(defaultSTUNList)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Link{
		cfg:      cfg,
		proto:    proto,
		bw:       bw,
		stuns:    stuns,
		sigURLs:  splitList(cfg.Signal),
		maxPeers: maxPeers,
		log:      logger,
		ctx:      ctx,
		cancel:   cancel,
		closing:  make(chan struct{}),
		sessions: make(map[Session]struct{}),
		dials:    make(map[string]*rtcEntry),
		offers:   make(map[string]*rtcEntry),
		inbox:    make(chan Session, 16),
		sem:      make(chan struct{}, maxPeers),
	}, nil
}

func validProto(p string) bool {
	switch p {
	case "quic", "hy2", "classic":
		return true
	}
	return false
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func backoffDelay(attempt int, base, max time.Duration) time.Duration {
	if attempt <= 0 {
		return base
	}
	shift := attempt
	if shift > 5 {
		shift = 5
	}
	d := base << uint(shift)
	if d > max || d <= 0 {
		d = max
	}
	if jitterMax := int64(d / 4); jitterMax > 0 {
		if n, err := rand.Int(rand.Reader, big.NewInt(jitterMax)); err == nil {
			d += time.Duration(n.Int64())
		}
	}
	return d
}

func (l *Link) certificate() (tls.Certificate, error) {
	l.certOnce.Do(func() {
		if l.cfg.Cert != nil {
			l.cert = *l.cfg.Cert
			return
		}
		c, _, err := generateNodeCert()
		l.cert, l.certErr = c, err
	})
	return l.cert, l.certErr
}

// Addr 返回本端首选直连地址 host:port（Config.DirectAddr 优先，否则自动探测）；未监听或 proto=classic 时为空。
func (l *Link) Addr() string {
	l.addrMu.Lock()
	defer l.addrMu.Unlock()
	if len(l.addrs) == 0 {
		return ""
	}
	return l.addrs[0]
}

// Addrs 返回本端全部对外宣告的直连候选地址 host:port（去重保序，默认路由出口 IP 优先）；未监听或 proto=classic 时为空。
func (l *Link) Addrs() []string {
	l.addrMu.Lock()
	defer l.addrMu.Unlock()
	if len(l.addrs) == 0 {
		return nil
	}
	out := make([]string, len(l.addrs))
	copy(out, l.addrs)
	return out
}

func (l *Link) setAddrs(addrs []string, port int) {
	l.addrMu.Lock()
	if len(addrs) == 0 {
		l.addrs = nil
	} else {
		l.addrs = append([]string(nil), addrs...)
	}
	l.dPort = port
	l.addrMu.Unlock()
}

func (l *Link) directPort() int {
	l.addrMu.Lock()
	defer l.addrMu.Unlock()
	return l.dPort
}

// Start 起信令注册循环（指数退避 1s→30s 重连）+ 直连 UDP 监听 + 网络指纹变化监听，阻塞到 ctx 结束或 Close。
func (l *Link) Start(ctx context.Context) error {
	select {
	case <-l.closing:
		return stdnet.ErrClosed
	default:
	}
	first := false
	l.startOnce.Do(func() { first = true })
	if !first {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-l.closing:
			return nil
		}
	}
	go l.directLoop(ctx)
	go l.runBroadcastResponder(ctx)
	go l.watchNetwork(ctx)
	if len(l.sigURLs) == 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-l.closing:
			return nil
		}
	}
	l.signalLoop(ctx)
	return nil
}

// Accept 取下一个已建立的入站会话（由 OFFER 触发，或直连监听接受）。
func (l *Link) Accept(ctx context.Context) (Session, error) {
	select {
	case <-l.closing:
		return nil, stdnet.ErrClosed
	default:
	}
	select {
	case s := <-l.inbox:
		return s, nil
	case <-l.closing:
		return nil, stdnet.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close 关闭 Link：关信令 WS、所有会话、进行中的尝试与直连监听。可重复调用。
func (l *Link) Close() error {
	l.closeOnce.Do(func() {
		close(l.closing)
		l.mu.Lock()
		l.closed = true
		sc := l.sc
		l.sc = nil
		sessions := make([]Session, 0, len(l.sessions))
		for s := range l.sessions {
			sessions = append(sessions, s)
		}
		l.sessions = make(map[Session]struct{})
		dials := make([]*rtcEntry, 0, len(l.dials))
		for _, e := range l.dials {
			dials = append(dials, e)
		}
		offers := make([]*rtcEntry, 0, len(l.offers))
		for _, e := range l.offers {
			offers = append(offers, e)
		}
		direct := l.direct
		l.mu.Unlock()

		l.cancel()
		if sc != nil {
			sc.shutdown()
		}
		for _, e := range dials {
			e.fail(stdnet.ErrClosed)
			_ = e.pc.Close()
		}
		for _, e := range offers {
			e.fail(stdnet.ErrClosed)
			_ = e.pc.Close()
		}
		for _, s := range sessions {
			_ = s.Close()
		}
		if direct != nil {
			_ = direct.udp.Close()
			if direct.tr != nil {
				_ = direct.tr.Close()
			}
		}
	})
	return nil
}

func (l *Link) emit(ev Event) {
	if l.cfg.OnEvent != nil {
		l.cfg.OnEvent(ev)
	}
}

// admit 登记一条新会话：MaxPeers 信号量（非阻塞，满则直接关并记 session.down）+ 事件上报。
func (l *Link) admit(sess Session) bool {
	select {
	case l.sem <- struct{}{}:
	default:
		l.log.Warn("net: max peers reached, dropping session", "peer", sess.PeerID())
		_ = sess.Close()
		l.emit(Event{Type: "session.down", PeerID: sess.PeerID(), Proto: sess.Proto(), Err: "max peers"})
		return false
	}
	l.mu.Lock()
	l.sessions[sess] = struct{}{}
	l.mu.Unlock()
	l.emit(Event{Type: "session.up", PeerID: sess.PeerID(), Proto: sess.Proto()})
	go func() {
		<-sess.Done()
		l.mu.Lock()
		delete(l.sessions, sess)
		l.mu.Unlock()
		<-l.sem
		l.emit(Event{Type: "session.down", PeerID: sess.PeerID(), Proto: sess.Proto()})
	}()
	return true
}

// pushInbox 把已登记的入站会话交给 Accept()（listener / 直连监听侧才调用；Dial 返回的会话不进 inbox）。
func (l *Link) pushInbox(sess Session) {
	select {
	case l.inbox <- sess:
	case <-l.closing:
		_ = sess.Close()
	}
}

// ---- 信令 ----

func (l *Link) currentSignaling() *signalingClient {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sc != nil && !l.sc.isClosed() {
		return l.sc
	}
	return nil
}

func (l *Link) sendLeave(peer, connID string) {
	if peer == "" {
		return
	}
	if sc := l.currentSignaling(); sc != nil {
		sc.sendLeave(peer, connID)
	}
}

func (l *Link) dropSignaling(sc *signalingClient, err error) {
	l.mu.Lock()
	if l.sc == sc {
		l.sc = nil
	}
	l.mu.Unlock()
	l.log.Info("net: signaling connection closed", "err", err)
}

// ensureSignaling 返回可用的信令连接；没有就用 cfg.PeerID 注册一条（单飞）。
func (l *Link) ensureSignaling(ctx context.Context) (*signalingClient, error) {
	if sc := l.currentSignaling(); sc != nil {
		return sc, nil
	}
	if len(l.sigURLs) == 0 {
		return nil, errors.New("net: no signaling server configured")
	}
	l.sigDialMu.Lock()
	defer l.sigDialMu.Unlock()
	if sc := l.currentSignaling(); sc != nil {
		return sc, nil
	}
	var lastErr error
	for _, broker := range l.sigURLs {
		dctx, cancel := context.WithTimeout(ctx, dialSignalTimeout)
		nsc, err := dialSignaling(dctx, broker, l.cfg.PeerID, randHex(8), l.handleSignal, l.log)
		cancel()
		if err != nil {
			lastErr = err
			if errors.Is(err, errIDTaken) {
				break
			}
			continue
		}
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			nsc.shutdown()
			return nil, stdnet.ErrClosed
		}
		l.sc = nsc
		l.mu.Unlock()
		nsc.setOnClose(func(err error) { l.dropSignaling(nsc, err) })
		return nsc, nil
	}
	if lastErr == nil {
		lastErr = errors.New("net: signaling unavailable")
	}
	return nil, lastErr
}

// signalingFor 为 Dial 取信令连接：broker 列表与 Link 配置一致时复用共享连接；否则为本次拨号单开一条。
func (l *Link) signalingFor(ctx context.Context, brokers []string) (*signalingClient, bool, error) {
	if sameStrings(brokers, l.sigURLs) {
		sc, err := l.ensureSignaling(ctx)
		return sc, true, err
	}
	var lastErr error
	for _, broker := range brokers {
		dctx, cancel := context.WithTimeout(ctx, dialSignalTimeout)
		sc, err := dialSignaling(dctx, broker, randHex(12), randHex(8), l.handleSignal, l.log)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		return sc, false, nil
	}
	if lastErr == nil {
		lastErr = errors.New("net: signaling unavailable")
	}
	return nil, false, lastErr
}

func (l *Link) signalLoop(ctx context.Context) {
	attempt := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.closing:
			return
		default:
		}
		sc, err := l.ensureSignaling(ctx)
		if err == nil {
			attempt = 0
			select {
			case <-ctx.Done():
				return
			case <-l.closing:
				return
			case <-sc.done:
				l.log.Info("net: signaling lost, reconnecting")
			}
			continue
		}
		if ctx.Err() != nil {
			return
		}
		l.log.Warn("net: signaling connect failed", "err", err)
		attempt++
		t := time.NewTimer(backoffDelay(attempt, time.Second, 30*time.Second))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-l.closing:
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (l *Link) forceSignalingReconnect() {
	l.mu.Lock()
	sc := l.sc
	l.sc = nil
	l.mu.Unlock()
	if sc != nil {
		sc.shutdown()
	}
}

// refreshDirectAddrs 在本机网卡/IP 变化时重新计算直连宣告地址列表，避免 invite 里的 d= 长期滞留旧 IP。
func (l *Link) refreshDirectAddrs() {
	l.mu.Lock()
	dl := l.direct
	l.mu.Unlock()
	if dl == nil || dl.udp == nil {
		return
	}
	local := dl.udp.LocalAddr()
	var boundPort int
	if ua, ok := local.(*stdnet.UDPAddr); ok {
		boundPort = ua.Port
	}
	l.setAddrs(l.advertisedAddrs(local), boundPort)
}

func (l *Link) watchNetwork(ctx context.Context) {
	stop := make(chan struct{})
	defer close(stop)
	go watchNetworkChanges(stop, 5*time.Second, func(oldFP, newFP string) {
		l.log.Info("net: network fingerprint changed, refreshing direct addrs and reconnecting signaling", "old", oldFP, "new", newFP)
		l.refreshDirectAddrs()
		l.forceSignalingReconnect()
	})
	select {
	case <-ctx.Done():
	case <-l.closing:
	}
}

// ---- OFFER metadata / 准入 ----

// offerMetadata 组 OFFER metadata：p2pd/1;proto=<p>[;auth=<hex>]。
func offerMetadata(proto, secret string) string {
	m := offerMetaPrefix + ";proto=" + proto
	if secret != "" {
		m += ";auth=" + offerAuth(secret)
	}
	return m
}

// offerAuth = hex(HMAC-SHA256(secret, "p2pdrive/offer/v1"))[:32]（与 identity.Gate.CheckOffer 同算法）。
func offerAuth(secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(offerAuthMessage))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// directMeta 是免信令直连会话的 metadata（QUIC ALPN / hy2 口令已完成 PSK 校验，使用合法 k=v 格式以通过 identity.Gate）。
func directMeta(proto, secret string) string {
	return offerMetadata(proto, secret) + ";direct=1"
}

func splitMeta(meta string) (kv map[string]string, ok bool) {
	parts := strings.Split(meta, ";")
	if len(parts) == 0 || parts[0] != offerMetaPrefix {
		return nil, false
	}
	kv = make(map[string]string, len(parts))
	for _, p := range parts[1:] {
		k, v, has := strings.Cut(p, "=")
		if !has || k == "" {
			return nil, false
		}
		kv[k] = v
	}
	return kv, true
}

// protoFromMeta 取 OFFER metadata 里的 proto；语法坏或 proto 非法返回 ""。
func protoFromMeta(meta string) string {
	kv, ok := splitMeta(meta)
	if !ok {
		return ""
	}
	p := strings.ToLower(kv["proto"])
	if !validProto(p) {
		return ""
	}
	return p
}

// authorize 执行 OFFER 先验：注入了 Authorize 就用它；nil 时退化为 Secret 比对（与 identity.Gate.CheckOffer 同语义）。
func (l *Link) authorize(meta string) error {
	if protoFromMeta(meta) == "" {
		return errors.New("net: malformed offer metadata")
	}
	if l.cfg.Authorize != nil {
		return l.cfg.Authorize(meta)
	}
	if l.cfg.Secret == "" {
		return nil
	}
	kv, _ := splitMeta(meta)
	got := kv["auth"]
	if got == "" {
		return errors.New("net: offer missing auth")
	}
	want := offerAuth(l.cfg.Secret)
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return errors.New("net: bad offer auth")
	}
	return nil
}

// ---- 信令消息路由 ----

func offerKey(src, connID string) string {
	return src + "\x00" + connID
}

func (l *Link) lookupDial(src, connID string) *rtcEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.dials[connID]
	if e == nil {
		return nil
	}
	if src != "" && e.peer != "" && src != e.peer {
		return nil
	}
	return e
}

func (l *Link) lookupOffer(src, connID string) *rtcEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.offers[offerKey(src, connID)]
}

// handleSignal 是 signalingClient 的 onSignal 回调（在信令 readLoop 协程里调用，不能阻塞）。
func (l *Link) handleSignal(typ, src string, sig pjSignal) {
	switch typ {
	case pjOffer:
		l.handleOffer(src, sig)
	case pjAnswer:
		e := l.lookupDial(src, sig.ConnectionID)
		if e == nil {
			return
		}
		if e.sdp.remoteLocked() {
			return
		}
		if err := e.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: sig.SDP.SDP}); err != nil {
			e.fail(fmt.Errorf("net: set remote answer: %w", err))
			return
		}
		e.sdp.onRemoteSet(e.pc)
		e.markAnswered()
	case pjCandidate:
		e := l.lookupDial(src, sig.ConnectionID)
		if e == nil {
			e = l.lookupOffer(src, sig.ConnectionID)
		}
		if e == nil {
			return
		}
		// remote 未 set 时 sdpState 自己会先缓冲，set 完再灌给 PeerConnection。
		e.sdp.onCandidate(e.pc, pjToCand(sig.Candidate))
	case pjLeave:
		e := l.lookupDial(src, sig.ConnectionID)
		if e == nil {
			e = l.lookupOffer(src, sig.ConnectionID)
		}
		if e != nil {
			e.fail(errors.New("net: peer left"))
		}
	}
}

// handleOffer 在 listener 侧处理一条 OFFER：先验 → 建 PC → 回 ANSWER，然后异步跑完整握手。
func (l *Link) handleOffer(src string, sig pjSignal) {
	connID := sig.ConnectionID
	proto := protoFromMeta(sig.Metadata)
	if proto == "" {
		l.rejectOffer(src, connID)
		return
	}
	if err := l.authorize(sig.Metadata); err != nil {
		l.log.Warn("net: offer rejected", "peer", src, "err", err)
		l.rejectOffer(src, connID)
		return
	}
	if src == "" || connID == "" {
		return
	}
	pc, err := l.newPeerConn()
	if err != nil {
		l.log.Warn("net: new peer connection failed", "err", err)
		l.rejectOffer(src, connID)
		return
	}
	e := newRTCEntry(src, connID, sig.Metadata, proto, pc)
	key := offerKey(src, connID)
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		_ = pc.Close()
		return
	}
	old := l.offers[key]
	l.offers[key] = e
	l.mu.Unlock()
	if old != nil {
		old.fail(errors.New("net: superseded by new offer"))
	}
	go l.runOffer(e, key, sig)
}

// rejectOffer：不该建会话的 OFFER（坏 metadata / 先验失败 / 建 PC 失败）只回 LEAVE，不建 WebRTC、不打洞。
func (l *Link) rejectOffer(peer, connID string) {
	if peer != "" && connID != "" {
		l.sendLeave(peer, connID)
	}
}

// runOffer 是 listener 侧一条 OFFER 的完整握手（独立协程）。
func (l *Link) runOffer(e *rtcEntry, key string, sig pjSignal) {
	ctx, cancel := context.WithTimeout(l.ctx, handshakeTimeout)
	defer cancel()

	done := false
	defer func() {
		l.mu.Lock()
		delete(l.offers, key)
		l.mu.Unlock()
		if !done {
			_ = e.pc.Close()
			l.sendLeave(e.peer, e.connID)
		}
	}()

	pc := e.pc
	ctlCh := make(chan *ctlChannel, 1)
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		// 协议只约定一条控制/数据通道：native dialer 建 "ctl"；浏览器/PeerJS 兼容客户端可能用
		// 自己的 label（如 "ctl"/"drive"），不能把 label 当成协议门槛——直接接受首条通道。
		select {
		case ctlCh <- newCtlChannel(dc):
		default:
		}
	})
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		if sc := l.currentSignaling(); sc != nil {
			_ = sc.sendSignal(pjCandidate, e.peer, pjSignal{
				Type:         "data",
				ConnectionID: e.connID,
				Candidate:    candToPJ(c.ToJSON()),
			})
		}
	})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		if st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
			e.fail(fmt.Errorf("net: peer connection %s", st))
		}
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sig.SDP.SDP}); err != nil {
		l.log.Warn("net: set remote offer failed", "peer", e.peer, "err", err)
		return
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		l.log.Warn("net: create answer failed", "peer", e.peer, "err", err)
		return
	}
	if err := pc.SetLocalDescription(answer); err != nil {
		l.log.Warn("net: set local answer failed", "peer", e.peer, "err", err)
		return
	}
	sc := l.currentSignaling()
	if sc == nil {
		return
	}
	if err := sc.sendSignal(pjAnswer, e.peer, pjSignal{
		Type:         "data",
		ConnectionID: e.connID,
		SDP:          pjSDP{Type: "answer", SDP: answer.SDP},
	}); err != nil {
		l.log.Warn("net: send answer failed", "peer", e.peer, "err", err)
		return
	}
	e.sdp.onRemoteSet(pc)

	var ctl *ctlChannel
	select {
	case ctl = <-ctlCh:
	case err := <-e.failCh:
		l.log.Warn("net: offer aborted", "peer", e.peer, "err", err)
		return
	case <-ctx.Done():
		l.log.Warn("net: offer timed out waiting ctl channel", "peer", e.peer)
		return
	}

	sess, err := l.handshakeListener(ctx, e, ctl, e.metaProto)
	if err != nil {
		l.log.Warn("net: offer handshake failed", "peer", e.peer, "err", err)
		return
	}
	if !l.admit(sess) {
		return
	}
	done = true
	l.pushInbox(sess)
}

// handshakeListener：ctl 上的协商（listener 侧，等 init 再回 init）+ 起承载。
func (l *Link) handshakeListener(ctx context.Context, e *rtcEntry, ctl *ctlChannel, offerProto string) (Session, error) {
	if err := ctl.waitOpen(ctx); err != nil {
		return nil, err
	}
	m, err := ctlRead(ctx, ctl)
	if err != nil {
		return nil, err
	}
	switch m.Type {
	case "error":
		return nil, fmt.Errorf("net: peer error: %s", m.Error)
	case "init":
	default:
		return nil, errors.New("net: expected init on ctl")
	}
	proto := strings.ToLower(strings.TrimSpace(m.Proto))
	if !validProto(proto) {
		_ = ctlSend(ctl, ctlMsg{Type: "error", Error: "bad proto"})
		return nil, fmt.Errorf("net: bad proto %q from peer", m.Proto)
	}
	if offerProto != "" && offerProto != proto {
		_ = ctlSend(ctl, ctlMsg{Type: "error", Error: "proto mismatch"})
		return nil, fmt.Errorf("net: proto mismatch: offer metadata %s, ctl %s", offerProto, proto)
	}
	// 两端 proto 必须一致；classic 是文档化的回退通路，任何节点都接受。
	if proto != l.proto && proto != "classic" {
		_ = ctlSend(ctl, ctlMsg{Type: "error", Error: "proto mismatch"})
		return nil, fmt.Errorf("net: proto mismatch: local %s, peer %s", l.proto, proto)
	}

	if proto == "classic" {
		// 对端（native dialer）带来的 DTLS 指纹绑定必须与其信令 id 一致；浏览器没带字段则跳过。
		if err := verifyDTLSIdentity(e.pc, m, e.peer); err != nil {
			_ = ctlSend(ctl, ctlMsg{Type: "error", Error: "identity mismatch"})
			return nil, err
		}
		id, pk, fp, sig := l.dtlsIdentity(e.pc)
		if err := ctlSend(ctl, ctlMsg{Type: "init", Proto: proto, ID: id, PK: pk, Fp: fp, Sig: sig}); err != nil {
			return nil, err
		}
		release := func() { _ = e.pc.Close() }
		return newClassicSession(e.peer, e.meta, ctl, false, release), nil
	}

	cert, err := l.certificate()
	if err != nil {
		return nil, err
	}
	agent, err := buildICEAgent(l.stuns)
	if err != nil {
		return nil, err
	}
	ufrag, pwd, err := agent.GetLocalUserCredentials()
	if err != nil {
		_ = agent.Close()
		return nil, err
	}
	if err := ctlSend(ctl, ctlMsg{Type: "init", Proto: proto, Bandwidth: l.bw, Ufrag: ufrag, Pwd: pwd}); err != nil {
		_ = agent.Close()
		return nil, err
	}
	_ = agent.OnCandidate(func(c ice.Candidate) {
		if c == nil {
			_ = ctlSend(ctl, ctlMsg{Type: "cand_end"})
			return
		}
		_ = ctlSend(ctl, ctlMsg{Type: "cand", Cand: c.Marshal()})
	})
	if err := agent.GatherCandidates(); err != nil {
		_ = agent.Close()
		return nil, err
	}

	sessCtx, sessCancel := context.WithCancel(context.Background())
	go e.ctlPump(sessCtx, ctl, agent)

	iceConn, err := agent.Accept(ctx, m.Ufrag, m.Pwd)
	if err != nil {
		sessCancel()
		_ = agent.Close()
		return nil, err
	}
	pConn := &icePacketConn{conn: iceConn}
	releaseNet := func() {
		sessCancel()
		_ = pConn.Close()
		_ = agent.Close()
		_ = e.pc.Close()
	}

	switch proto {
	case "quic":
		tr, qc, err := quicServer(ctx, pConn, cert, l.cfg.Secret)
		if err != nil {
			releaseNet()
			return nil, err
		}
		release := func() {
			releaseNet()
			_ = tr.Close()
		}
		return newQUICSession(e.peer, e.meta, qc, tr, release), nil
	case "hy2":
		inbox := make(chan Stream, 16)
		srv, err := hy2NewServer(pConn, cert, l.cfg.Secret, l.bw, inbox, nil)
		if err != nil {
			releaseNet()
			return nil, err
		}
		return newHy2ServerSession(e.peer, e.meta, srv, inbox, releaseNet), nil
	}
	releaseNet()
	return nil, fmt.Errorf("net: unsupported proto %q", proto)
}

// ---- 拨号 ----

// Dial 拨一个 peer；Direct 非空时免信令直连 host:port（只支持 quic/hy2）。
// Timeout 默认 20s；proto/secret/signal 可在 DialOptions 里覆盖。
// collectDirects 合并去重 DialOptions.Direct 与 Directs（保序）。
func collectDirects(single string, many []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(many)+1)
	add := func(raw string) {
		for _, part := range splitList(raw) {
			if _, ok := seen[part]; ok {
				continue
			}
			seen[part] = struct{}{}
			out = append(out, part)
		}
	}
	for _, d := range many {
		add(d)
	}
	add(single)
	return out
}

func (l *Link) Dial(ctx context.Context, peerID string, o DialOptions) (Session, error) {
	select {
	case <-l.closing:
		return nil, stdnet.ErrClosed
	default:
	}
	directs := collectDirects(o.Direct, o.Directs)
	if peerID == "" && len(directs) == 0 {
		return nil, errors.New("net: empty peerID")
	}
	proto := strings.ToLower(strings.TrimSpace(o.Proto))
	if proto == "" {
		proto = l.proto
	}
	if !validProto(proto) {
		return nil, fmt.Errorf("net: invalid proto %q", o.Proto)
	}
	secret := l.cfg.Secret
	if o.Secret != "" {
		secret = o.Secret
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = defaultDialTimeout
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stopAfter := context.AfterFunc(l.ctx, cancel)
	defer stopAfter()

	brokers := splitList(o.Signal)
	if len(brokers) == 0 {
		brokers = l.sigURLs
	}

	canDirect := proto != "classic"
	canBroadcast := canDirect && peerID != "" && !o.DisableBroadcast && !l.cfg.DisableBroadcast
	canSignal := peerID != "" && len(brokers) > 0

	if !canDirect {
		// classic 仅支持 WebRTC 信令；即便 invite 带了 d= 也忽略并直接走信令，不报错。
		directs = nil
		if !canSignal {
			return nil, errors.New("net: no signaling server configured (classic does not support direct dial)")
		}
	} else if len(directs) == 0 && !canBroadcast && !canSignal {
		return nil, errors.New("net: no signaling server configured (use Direct)")
	}

	raceCtx, raceCancel := context.WithCancel(dctx)
	defer raceCancel()

	winCh := make(chan Session, 1)
	var (
		winMu    sync.Mutex
		won      bool
		admitErr error
	)
	claim := func(sess Session) bool {
		winMu.Lock()
		if won {
			winMu.Unlock()
			_ = sess.Close()
			return false
		}
		if !l.admit(sess) {
			won = true
			admitErr = errors.New("net: max peers reached")
			winMu.Unlock()
			_ = sess.Close()
			raceCancel()
			return false
		}
		won = true
		winMu.Unlock()
		winCh <- sess
		raceCancel()
		return true
	}

	var (
		errMu sync.Mutex
		errs  []string
	)
	recordErr := func(tag string, err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		errs = append(errs, tag+": "+err.Error())
		errMu.Unlock()
	}

	var (
		fastWG   sync.WaitGroup
		allWG    sync.WaitGroup
		seenMu   sync.Mutex
		seenAddr = make(map[string]struct{}, len(directs)+4)
	)

	launchDirect := func(addr string) {
		if !canDirect || addr == "" {
			return
		}
		seenMu.Lock()
		if _, ok := seenAddr[addr]; ok {
			seenMu.Unlock()
			return
		}
		seenAddr[addr] = struct{}{}
		seenMu.Unlock()

		fastWG.Add(1)
		allWG.Add(1)
		go func(target string) {
			defer fastWG.Done()
			defer allWG.Done()
			actx := raceCtx
			var acancel context.CancelFunc
			if canSignal && timeout > directAttemptTimeout {
				actx, acancel = context.WithTimeout(raceCtx, directAttemptTimeout)
				defer acancel()
			}
			sess, err := l.dialDirect(actx, peerID, target, proto, secret)
			if err != nil {
				recordErr("direct("+target+")", err)
				return
			}
			claim(sess)
		}(addr)
	}

	// 阶段 1（t=0）：所有 d= 直连候选地址全量并发拨号。
	for _, addr := range directs {
		launchDirect(addr)
	}

	// 阶段 1b（t=0）：并行发起局域网 UDP 广播发现，收到应答立即加入直连竞速池。
	if canBroadcast {
		foundCh := make(chan string, 16)
		bPort := l.broadcastPort(o.BroadcastPort)
		fastWG.Add(1)
		allWG.Add(1)
		go func() {
			defer fastWG.Done()
			defer allWG.Done()
			defer close(foundCh)
			discoverLAN(raceCtx, peerID, proto, secret, bPort, foundCh)
		}()
		fastWG.Add(1)
		allWG.Add(1)
		go func() {
			defer fastWG.Done()
			defer allWG.Done()
			for addr := range foundCh {
				launchDirect(addr)
			}
		}()
	}

	fastDone := make(chan struct{})
	go func() {
		fastWG.Wait()
		close(fastDone)
	}()

	// 阶段 2（回退 / Happy Eyeballs 并发竞速）：
	// 若存在直连/广播尝试，先给 400ms 局域网先发窗口（或全失败立刻触发），随后并发拉起信令打洞。
	if canSignal {
		allWG.Add(1)
		go func() {
			defer allWG.Done()
			if len(directs) > 0 || canBroadcast {
				timer := time.NewTimer(directHeadStart)
				select {
				case <-timer.C:
				case <-fastDone:
				case <-raceCtx.Done():
					timer.Stop()
					return
				}
				timer.Stop()
			}
			if raceCtx.Err() != nil {
				return
			}
			sess, err := l.dialSignaling(raceCtx, peerID, proto, secret, brokers)
			if err != nil {
				recordErr("signal", err)
				return
			}
			claim(sess)
		}()
	}

	allDone := make(chan struct{})
	go func() {
		allWG.Wait()
		close(allDone)
	}()

	select {
	case sess := <-winCh:
		return sess, nil
	case <-allDone:
		select {
		case sess := <-winCh:
			return sess, nil
		default:
		}
		winMu.Lock()
		aErr := admitErr
		winMu.Unlock()
		if aErr != nil {
			return nil, aErr
		}
		errMu.Lock()
		msg := strings.Join(errs, "; ")
		errMu.Unlock()
		if msg != "" {
			return nil, fmt.Errorf("net: dial %s failed (%s)", peerID, msg)
		}
		if dctx.Err() != nil {
			return nil, fmt.Errorf("net: dial %s: %w", peerID, dctx.Err())
		}
		return nil, errors.New("net: dial failed")
	}
}

// dialSignaling 走 PeerJS WS 信令 → WebRTC(ctl) → classic/ICE+(quic|hy2) 建立会话。
func (l *Link) dialSignaling(dctx context.Context, peerID, proto, secret string, brokers []string) (Session, error) {
	sc, shared, err := l.signalingFor(dctx, brokers)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok && !shared {
			sc.shutdown()
		}
	}()

	pc, err := l.newPeerConn()
	if err != nil {
		return nil, err
	}
	ordered := true
	dc, err := pc.CreateDataChannel(ctlDataChannelLabel, &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	ctl := newCtlChannel(dc)

	connID := "p2p-" + randHex(6)
	e := newRTCEntry(peerID, connID, "", proto, pc)
	l.mu.Lock()
	l.dials[connID] = e
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		if l.dials[connID] == e {
			delete(l.dials, connID)
		}
		l.mu.Unlock()
		if !ok {
			_ = pc.Close()
			l.sendLeave(peerID, connID)
		}
	}()

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		_ = sc.sendSignal(pjCandidate, peerID, pjSignal{
			Type:         "data",
			ConnectionID: connID,
			Candidate:    candToPJ(c.ToJSON()),
		})
	})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		if st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
			e.fail(fmt.Errorf("net: peer connection %s", st))
		}
	})

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return nil, err
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		return nil, err
	}
	reliable := true
	if err := sc.sendSignal(pjOffer, peerID, pjSignal{
		SDP:           pjSDP{Type: "offer", SDP: offer.SDP},
		Type:          "data",
		ConnectionID:  connID,
		Label:         ctlDataChannelLabel,
		Metadata:      offerMetadata(proto, secret),
		Reliable:      &reliable,
		Serialization: "default",
	}); err != nil {
		return nil, err
	}

	select {
	case <-e.answered:
	case err := <-e.failCh:
		return nil, err
	case <-dctx.Done():
		return nil, fmt.Errorf("net: dial %s: %w", peerID, dctx.Err())
	}

	sess, err := l.handshakeDialer(dctx, e, ctl, proto, secret)
	if err != nil {
		return nil, err
	}
	ok = true
	if !shared {
		go func() {
			<-sess.Done()
			sc.shutdown()
		}()
	}
	return sess, nil
}

// handshakeDialer：ctl 上的协商（dialer 侧，先发 init）+ 起承载。
func (l *Link) handshakeDialer(ctx context.Context, e *rtcEntry, ctl *ctlChannel, proto, secret string) (Session, error) {
	if err := ctl.waitOpen(ctx); err != nil {
		return nil, err
	}
	if proto == "classic" {
		id, pk, fp, sig := l.dtlsIdentity(e.pc)
		if err := ctlSend(ctl, ctlMsg{Type: "init", Proto: proto, ID: id, PK: pk, Fp: fp, Sig: sig}); err != nil {
			return nil, err
		}
		m, err := ctlRead(ctx, ctl)
		if err != nil {
			return nil, err
		}
		switch m.Type {
		case "error":
			return nil, fmt.Errorf("net: peer rejected session: %s", m.Error)
		case "init":
			if m.Proto != proto {
				_ = ctlSend(ctl, ctlMsg{Type: "error", Error: "proto mismatch"})
				return nil, fmt.Errorf("net: proto mismatch: local %s, peer %s", proto, m.Proto)
			}
			// 对端（节点）必须证明自己持有 e.peer 的 Ed25519 私钥，且指纹等于其 DTLS 证书。
			if err := verifyDTLSIdentity(e.pc, m, e.peer); err != nil {
				_ = ctlSend(ctl, ctlMsg{Type: "error", Error: "identity mismatch"})
				return nil, err
			}
			release := func() { _ = e.pc.Close() }
			return newClassicSession(e.peer, "", ctl, true, release), nil
		default:
			return nil, errors.New("net: unexpected ctl message")
		}
	}

	agent, err := buildICEAgent(l.stuns)
	if err != nil {
		return nil, err
	}
	ufrag, pwd, err := agent.GetLocalUserCredentials()
	if err != nil {
		_ = agent.Close()
		return nil, err
	}
	if err := ctlSend(ctl, ctlMsg{Type: "init", Proto: proto, Bandwidth: l.bw, Ufrag: ufrag, Pwd: pwd}); err != nil {
		_ = agent.Close()
		return nil, err
	}
	_ = agent.OnCandidate(func(c ice.Candidate) {
		if c == nil {
			_ = ctlSend(ctl, ctlMsg{Type: "cand_end"})
			return
		}
		_ = ctlSend(ctl, ctlMsg{Type: "cand", Cand: c.Marshal()})
	})
	if err := agent.GatherCandidates(); err != nil {
		_ = agent.Close()
		return nil, err
	}

	remoteUfrag, remotePwd := "", ""
	for remoteUfrag == "" {
		m, err := ctlRead(ctx, ctl)
		if err != nil {
			_ = agent.Close()
			return nil, err
		}
		switch m.Type {
		case "error":
			_ = agent.Close()
			return nil, fmt.Errorf("net: peer rejected session: %s", m.Error)
		case "init":
			if m.Proto != proto {
				_ = ctlSend(ctl, ctlMsg{Type: "error", Error: "proto mismatch"})
				_ = agent.Close()
				return nil, fmt.Errorf("net: proto mismatch: local %s, peer %s", proto, m.Proto)
			}
			if m.Ufrag == "" || m.Pwd == "" {
				_ = agent.Close()
				return nil, errors.New("net: peer init missing ICE credentials")
			}
			remoteUfrag, remotePwd = m.Ufrag, m.Pwd
		}
	}

	sessCtx, sessCancel := context.WithCancel(context.Background())
	go e.ctlPump(sessCtx, ctl, agent)

	iceConn, err := agent.Dial(ctx, remoteUfrag, remotePwd)
	if err != nil {
		sessCancel()
		_ = agent.Close()
		return nil, err
	}
	pConn := &icePacketConn{conn: iceConn}
	releaseNet := func() {
		sessCancel()
		_ = pConn.Close()
		_ = agent.Close()
		_ = e.pc.Close()
	}

	switch proto {
	case "quic":
		tr, qc, err := quicClient(ctx, pConn, pConn.LocalAddr(), secret, e.peer)
		if err != nil {
			releaseNet()
			return nil, err
		}
		release := func() {
			releaseNet()
			_ = tr.Close()
		}
		return newQUICSession(e.peer, "", qc, tr, release), nil
	case "hy2":
		cli, err := hy2Dial(pConn, pConn.LocalAddr(), secret, l.bw, e.peer)
		if err != nil {
			releaseNet()
			return nil, err
		}
		return newHy2ClientSession(e.peer, "", cli, releaseNet), nil
	}
	releaseNet()
	return nil, fmt.Errorf("net: unsupported proto %q", proto)
}

// dialDirect 免信令直连 host:port（quic / hy2）。
func (l *Link) dialDirect(ctx context.Context, peerID, addr, proto, secret string) (Session, error) {
	raddr, err := stdnet.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("net: bad direct addr %q: %w", addr, err)
	}
	network := "udp4"
	if raddr.IP != nil && raddr.IP.To4() == nil {
		network = "udp6"
	}
	uc, err := stdnet.ListenUDP(network, nil)
	if err != nil {
		return nil, err
	}
	sessPeer := peerID
	if sessPeer == "" {
		sessPeer = addr
	}
	meta := directMeta(proto, secret)
	switch proto {
	case "quic":
		tr, qc, err := quicClient(ctx, uc, raddr, secret, peerID)
		if err != nil {
			_ = uc.Close()
			return nil, err
		}
		release := func() { _ = uc.Close() }
		return newQUICSession(sessPeer, meta, qc, tr, release), nil
	case "hy2":
		cli, err := hy2Dial(uc, raddr, secret, l.bw, peerID)
		if err != nil {
			_ = uc.Close()
			return nil, err
		}
		release := func() { _ = uc.Close() }
		return newHy2ClientSession(sessPeer, meta, cli, release), nil
	}
	_ = uc.Close()
	return nil, fmt.Errorf("net: direct dial does not support proto %q", proto)
}

// ---- 直连监听（Config.ListenAddr / Addr()）----

func (l *Link) directLoop(ctx context.Context) {
	if l.proto == "classic" {
		return
	}
	addr := l.cfg.ListenAddr
	if addr == "" {
		addr = ":0"
	}
	udpAddr, err := stdnet.ResolveUDPAddr("udp", addr)
	if err != nil {
		l.log.Warn("net: bad ListenAddr", "addr", addr, "err", err)
		return
	}
	udp, err := stdnet.ListenUDP("udp", udpAddr)
	if err != nil {
		l.log.Warn("net: direct listen failed", "addr", addr, "err", err)
		return
	}
	dl := &directListener{udp: udp}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		_ = udp.Close()
		return
	}
	l.direct = dl
	l.mu.Unlock()
	var boundPort int
	if ua, ok := udp.LocalAddr().(*stdnet.UDPAddr); ok {
		boundPort = ua.Port
	}
	l.setAddrs(l.advertisedAddrs(udp.LocalAddr()), boundPort)
	defer func() {
		l.setAddrs(nil, 0)
		_ = udp.Close()
	}()

	cert, err := l.certificate()
	if err != nil {
		l.log.Warn("net: generate cert failed", "err", err)
		return
	}

	switch l.proto {
	case "quic":
		tr := &quic.Transport{Conn: udp}
		dl.tr = tr
		ln, err := tr.Listen(quicServerTLS(cert, l.cfg.Secret), defaultQUICConfig())
		if err != nil {
			l.log.Warn("net: direct quic listen failed", "err", err)
			_ = tr.Close()
			return
		}
		dl.ln = ln
		for {
			qc, err := ln.Accept(ctx)
			if err != nil {
				_ = tr.Close()
				return
			}
			peer := ""
			if ra := qc.RemoteAddr(); ra != nil {
				peer = ra.String()
			}
			// tr 是多个直连会话共享的，交给会话的 tr 传 nil（Close 只关这条 QUIC 连接）。
			if sess := newQUICSession(peer, directMeta("quic", l.cfg.Secret), qc, nil, nil); l.admit(sess) {
				l.pushInbox(sess)
			}
		}
	case "hy2":
		inbox := make(chan Stream, 16)
		var (
			hyMu   sync.Mutex
			active *hy2Session
			srv    hyServer.Server
		)
		// 按需建会话且共享底层 hyServer.Server：前一个会话 Close() 不关闭 srv，
		// 后续客户端连入并认证通过时自动创建新会话入队，避免首次断开后整个监听瘫痪。
		onAuth := func(addr stdnet.Addr) {
			peer := ""
			if addr != nil {
				peer = addr.String()
			}
			hyMu.Lock()
			needNew := active == nil
			if !needNew {
				select {
				case <-active.done:
					needNew = true
				default:
				}
			}
			if !needNew {
				hyMu.Unlock()
				return
			}
			sess := &hy2Session{
				peerID:    peer,
				meta:      directMeta("hy2", l.cfg.Secret),
				srv:       srv,
				sharedSrv: true,
				inbox:     inbox,
				done:      make(chan struct{}),
			}
			active = sess
			hyMu.Unlock()
			if l.admit(sess) {
				l.pushInbox(sess)
			} else {
				_ = sess.Close()
			}
		}
		srv, err = hy2NewServer(udp, cert, l.cfg.Secret, l.bw, inbox, onAuth)
		if err != nil {
			l.log.Warn("net: direct hy2 listen failed", "err", err)
			return
		}
		go func() { _ = srv.Serve() }()
		select {
		case <-ctx.Done():
		case <-l.closing:
		}
		_ = srv.Close()
		hyMu.Lock()
		cur := active
		hyMu.Unlock()
		if cur != nil {
			_ = cur.Close()
		}
	}
}

// advertisedAddrs 决定 Addr()/Addrs() 对外宣告的全部直连候选 host:port：
// Config.DirectAddr 优先（支持逗号分隔多地址）；若显式绑定了具体 IP 则只宣告该 IP；
// 若绑定 0.0.0.0 / ::（如默认 :0），则收集本机全部可用非回环网卡 IP（默认路由出口 IP 排首位）。
func (l *Link) advertisedAddrs(local stdnet.Addr) []string {
	if l.cfg.DirectAddr != "" {
		return splitList(l.cfg.DirectAddr)
	}
	ua, ok := local.(*stdnet.UDPAddr)
	if !ok {
		return nil
	}
	portStr := strconv.Itoa(ua.Port)
	if ua.IP != nil && !ua.IP.IsUnspecified() {
		return []string{stdnet.JoinHostPort(ua.IP.String(), portStr)}
	}
	ips := allLocalIPs()
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, stdnet.JoinHostPort(ip, portStr))
	}
	return out
}

// defaultRouteIPv4 通过查本地路由表（UDP Dial 不发包）获取默认出口 IPv4。
func defaultRouteIPv4() string {
	c, err := stdnet.Dial("udp4", "192.0.2.1:80")
	if err != nil {
		return ""
	}
	defer c.Close()
	if ua, ok := c.LocalAddr().(*stdnet.UDPAddr); ok && ua.IP != nil {
		if v4 := ua.IP.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsLinkLocalUnicast() {
			return v4.String()
		}
	}
	return ""
}

// allLocalIPs 枚举本机全部可用的非回环、非链路本地 IP（顺序：默认路由 IPv4 → 其余 IPv4 → 全局 IPv6）。
func allLocalIPs() []string {
	var v4s, v6s []string
	seen := make(map[string]struct{})
	addV4 := func(ip string) {
		if ip == "" {
			return
		}
		if _, ok := seen[ip]; ok {
			return
		}
		seen[ip] = struct{}{}
		v4s = append(v4s, ip)
	}
	addV6 := func(ip string) {
		if ip == "" {
			return
		}
		if _, ok := seen[ip]; ok {
			return
		}
		seen[ip] = struct{}{}
		v6s = append(v6s, ip)
	}

	addV4(defaultRouteIPv4())

	if ifaces, err := stdnet.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.Flags&stdnet.FlagUp == 0 || iface.Flags&stdnet.FlagLoopback != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipn, ok := a.(*stdnet.IPNet)
				if !ok || ipn.IP == nil || ipn.IP.IsLoopback() || ipn.IP.IsLinkLocalUnicast() || ipn.IP.IsLinkLocalMulticast() {
					continue
				}
				if v4 := ipn.IP.To4(); v4 != nil {
					addV4(v4.String())
				} else if ipn.IP.IsGlobalUnicast() {
					addV6(ipn.IP.String())
				}
			}
		}
	}
	out := append(v4s, v6s...)
	if len(out) == 0 {
		return []string{"127.0.0.1"}
	}
	return out
}

// newPeerConn 构建针对多网络环境优化的 PeerConnection（pion/webrtc）。
func (l *Link) newPeerConn() (*webrtc.PeerConnection, error) {
	se := webrtc.SettingEngine{}
	se.SetICETimeouts(10*time.Second, 25*time.Second, 2*time.Second)
	se.SetIncludeLoopbackCandidate(true)
	api := webrtc.NewAPI(webrtc.WithSettingEngine(se))
	var servers []webrtc.ICEServer
	if len(l.stuns) > 0 {
		servers = append(servers, webrtc.ICEServer{URLs: l.stuns})
	}
	return api.NewPeerConnection(webrtc.Configuration{ICEServers: servers})
}
