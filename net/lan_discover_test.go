package net

import (
	"context"
	"io"
	stdnet "net"
	"reflect"
	"testing"
	"time"
)

func pickFreeUDPPort(t *testing.T) int {
	t.Helper()
	c, err := stdnet.ListenUDP("udp4", &stdnet.UDPAddr{IP: stdnet.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("pickFreeUDPPort: %v", err)
	}
	port := c.LocalAddr().(*stdnet.UDPAddr).Port
	_ = c.Close()
	return port
}

// TestLinkMultiDirectParallel 验证多个重复 d= 地址并发拨号：前面有不可达地址时不阻塞，直连可达地址立刻成功。
func TestLinkMultiDirectParallel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	const secret = "multi-direct-secret"
	listener := newTestLink(t, Config{
		PeerID:           "multi-" + randHex(3),
		Secret:           secret,
		Proto:            "quic",
		DisableBroadcast: true,
	})
	go func() { _ = listener.Start(ctx) }()

	var addrs []string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if addrs = listener.Addrs(); len(addrs) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(addrs) == 0 {
		t.Fatalf("listener Addrs() stayed empty")
	}

	accepted := make(chan Session, 1)
	go func() {
		s, err := listener.Accept(ctx)
		if err == nil {
			accepted <- s
		}
	}()

	dialer := newTestLink(t, Config{
		PeerID:           "multi-d-" + randHex(3),
		Secret:           secret,
		Proto:            "quic",
		DisableBroadcast: true,
	})
	// 前两个候选地址故意不可达，第三个是真实监听地址
	candidates := []string{"127.0.0.1:1", "192.0.2.1:9", addrs[0]}
	ds, err := dialer.Dial(ctx, listener.cfg.PeerID, DialOptions{
		Directs:          candidates,
		DisableBroadcast: true,
		Timeout:          10 * time.Second,
	})
	if err != nil {
		t.Fatalf("multi-direct dial failed: %v", err)
	}
	defer func() { _ = ds.Close() }()

	select {
	case ls := <-accepted:
		defer func() { _ = ls.Close() }()
	case <-ctx.Done():
		t.Fatalf("listener accept timed out")
	}
}

// TestLinkDirectFallbackToSignaling 验证 d= 全部不可达时，自动回退到信令打洞成功，不再死磕直连报错。
func TestLinkDirectFallbackToSignaling(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	broker := newFakeBroker(t)
	const secret = "fallback-secret"
	listener := newTestLink(t, Config{
		PeerID:           "fb-l-" + randHex(3),
		Secret:           secret,
		Signal:           broker.url(),
		Proto:            "quic",
		DisableBroadcast: true,
	})
	go func() { _ = listener.Start(ctx) }()
	broker.waitPeer(t, listener.cfg.PeerID)

	accepted := make(chan Session, 1)
	go func() {
		s, err := listener.Accept(ctx)
		if err == nil {
			accepted <- s
		}
	}()

	dialer := newTestLink(t, Config{
		PeerID:           "fb-d-" + randHex(3),
		Secret:           secret,
		Signal:           broker.url(),
		Proto:            "quic",
		DisableBroadcast: true,
	})
	ds, err := dialer.Dial(ctx, listener.cfg.PeerID, DialOptions{
		Directs:          []string{"127.0.0.1:1", "192.0.2.1:9"},
		DisableBroadcast: true,
		Timeout:          15 * time.Second,
	})
	if err != nil {
		t.Fatalf("expected fallback to signaling, got error: %v", err)
	}
	defer func() { _ = ds.Close() }()

	select {
	case ls := <-accepted:
		defer func() { _ = ls.Close() }()
	case <-ctx.Done():
		t.Fatalf("listener accept timed out")
	}
}

// TestLinkClassicIgnoresDirects 验证 classic 协议拿到带 d= 的 invite 时忽略 d= 并直接走信令，不报 direct dial 错误。
func TestLinkClassicIgnoresDirects(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	broker := newFakeBroker(t)
	listener := newTestLink(t, Config{
		PeerID: "classic-l-" + randHex(3),
		Signal: broker.url(),
		Proto:  "classic",
	})
	go func() { _ = listener.Start(ctx) }()
	broker.waitPeer(t, listener.cfg.PeerID)

	accepted := make(chan Session, 1)
	go func() {
		s, err := listener.Accept(ctx)
		if err == nil {
			accepted <- s
		}
	}()

	dialer := newTestLink(t, Config{
		PeerID: "classic-d-" + randHex(3),
		Signal: broker.url(),
		Proto:  "classic",
	})
	ds, err := dialer.Dial(ctx, listener.cfg.PeerID, DialOptions{
		Proto:   "classic",
		Directs: []string{"192.0.2.1:9000", "10.0.0.1:9000"},
		Timeout: 15 * time.Second,
	})
	if err != nil {
		t.Fatalf("classic dial with directs failed: %v", err)
	}
	defer func() { _ = ds.Close() }()

	select {
	case ls := <-accepted:
		defer func() { _ = ls.Close() }()
	case <-ctx.Done():
		t.Fatalf("classic accept timed out")
	}
}

// TestLinkBroadcastDiscoverQuic 验证纯局域网无信令、无 d= 参数时，通过 UDP 广播自动发现节点并建立 QUIC 会话。
func TestLinkBroadcastDiscoverQuic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	bcastPort := pickFreeUDPPort(t)
	const secret = "lan-bcast-secret"
	listener := newTestLink(t, Config{
		PeerID:        "bcast-l-" + randHex(3),
		Secret:        secret,
		Proto:         "quic",
		BroadcastPort: bcastPort,
	})
	go func() { _ = listener.Start(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if listener.Addr() != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if listener.Addr() == "" {
		t.Fatalf("listener Addr() stayed empty")
	}

	accepted := make(chan Session, 1)
	go func() {
		s, err := listener.Accept(ctx)
		if err == nil {
			accepted <- s
		}
	}()

	// 拨号端既不配置 Signal 也不传 Direct/Directs，仅凭 PeerID 靠局域网广播发现
	dialer := newTestLink(t, Config{
		PeerID:        "bcast-d-" + randHex(3),
		Secret:        secret,
		Proto:         "quic",
		BroadcastPort: bcastPort,
	})
	ds, err := dialer.Dial(ctx, listener.cfg.PeerID, DialOptions{
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("broadcast discover dial failed: %v", err)
	}
	defer func() { _ = ds.Close() }()

	var ls Session
	select {
	case ls = <-accepted:
		defer func() { _ = ls.Close() }()
	case <-ctx.Done():
		t.Fatalf("broadcast accept timed out")
	}

	st, err := ds.OpenStream(ctx)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	go func() { _, _ = st.Write([]byte("lan!")) }()
	st2, err := ls.AcceptStream()
	if err != nil {
		t.Fatalf("accept stream: %v", err)
	}
	buf := make([]byte, 4)
	_ = st2.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(st2, buf); err != nil {
		t.Fatalf("stream read: %v", err)
	}
	if string(buf) != "lan!" {
		t.Fatalf("got %q, want %q", buf, "lan!")
	}
}

// TestLinkRefreshDirectAddrs 验证网络变化回调 refreshDirectAddrs 可安全刷新 Addrs() 与 directPort()。
func TestLinkRefreshDirectAddrs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	listener := newTestLink(t, Config{
		PeerID:           "refresh-" + randHex(3),
		Proto:            "quic",
		DisableBroadcast: true,
	})
	go func() { _ = listener.Start(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(listener.Addrs()) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(listener.Addrs()) == 0 || listener.directPort() <= 0 {
		t.Fatalf("initial addrs=%v port=%d", listener.Addrs(), listener.directPort())
	}
	// 清空后调用 refreshDirectAddrs 应重新恢复出可用地址与端口
	listener.setAddrs(nil, 0)
	listener.refreshDirectAddrs()
	if len(listener.Addrs()) == 0 || listener.directPort() <= 0 {
		t.Fatalf("after refreshDirectAddrs: addrs=%v port=%d", listener.Addrs(), listener.directPort())
	}
}

// TestLinkDirectMetaFormat 验证 directMeta 输出符合 k=v 规范，避免被 identity.Gate 误判为非法 offerMeta。
func TestLinkDirectMetaFormat(t *testing.T) {
	meta := directMeta("quic", "s3cret")
	kv, ok := splitMeta(meta)
	if !ok {
		t.Fatalf("splitMeta(%q) returned ok=false", meta)
	}
	if kv["proto"] != "quic" || kv["direct"] != "1" || kv["auth"] == "" {
		t.Fatalf("unexpected directMeta kv=%v (raw=%q)", kv, meta)
	}
	l := newTestLink(t, Config{PeerID: "meta-l-" + randHex(3), Secret: "s3cret", Proto: "quic", DisableBroadcast: true})
	if err := l.authorize(meta); err != nil {
		t.Fatalf("authorize matching secret failed: %v", err)
	}
	lWrong := newTestLink(t, Config{PeerID: "meta-w-" + randHex(3), Secret: "other", Proto: "quic", DisableBroadcast: true})
	if err := lWrong.authorize(meta); err == nil {
		t.Fatalf("authorize wrong secret unexpectedly succeeded")
	}

	metaNoSecret := directMeta("hy2", "")
	kv2, ok := splitMeta(metaNoSecret)
	if !ok || kv2["proto"] != "hy2" || kv2["direct"] != "1" || kv2["auth"] != "" {
		t.Fatalf("unexpected no-secret directMeta kv=%v (raw=%q)", kv2, metaNoSecret)
	}
}

// TestLinkDirectAddrMultiAndCollectDirects 验证多地址 DirectAddr 配置与 collectDirects 合并去重保序。
func TestLinkDirectAddrMultiAndCollectDirects(t *testing.T) {
	got := collectDirects("10.0.0.5:9000", []string{"192.168.1.10:9000", "10.0.0.5:9000, [fe80::1]:9000", ""})
	want := []string{"192.168.1.10:9000", "10.0.0.5:9000", "[fe80::1]:9000"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("collectDirects = %v, want %v", got, want)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l := newTestLink(t, Config{
		PeerID:           "multi-cfg-" + randHex(3),
		Proto:            "quic",
		DirectAddr:       "192.168.1.10:9000, 10.0.0.5:9000",
		DisableBroadcast: true,
	})
	go func() { _ = l.Start(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(l.Addrs()) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	wantAddrs := []string{"192.168.1.10:9000", "10.0.0.5:9000"}
	if !reflect.DeepEqual(l.Addrs(), wantAddrs) || l.Addr() != wantAddrs[0] {
		t.Fatalf("Addrs()=%v Addr()=%q, want %v", l.Addrs(), l.Addr(), wantAddrs)
	}
}

// TestLinkDirectWinsOverBrokenSignaling 验证直连可达时即使信令不可达也不被阻塞或报错。
func TestLinkDirectWinsOverBrokenSignaling(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const secret = "direct-over-broken-sig"
	listener := newTestLink(t, Config{
		PeerID:           "dw-l-" + randHex(3),
		Secret:           secret,
		Proto:            "quic",
		DisableBroadcast: true,
	})
	go func() { _ = listener.Start(ctx) }()

	var addrs []string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if addrs = listener.Addrs(); len(addrs) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(addrs) == 0 {
		t.Fatalf("listener Addrs() stayed empty")
	}

	accepted := make(chan Session, 1)
	go func() {
		s, err := listener.Accept(ctx)
		if err == nil {
			accepted <- s
		}
	}()

	dialer := newTestLink(t, Config{
		PeerID:           "dw-d-" + randHex(3),
		Secret:           secret,
		Signal:           "ws://127.0.0.1:1",
		Proto:            "quic",
		DisableBroadcast: true,
	})
	ds, err := dialer.Dial(ctx, listener.cfg.PeerID, DialOptions{
		Directs:          []string{addrs[0]},
		DisableBroadcast: true,
		Timeout:          8 * time.Second,
	})
	if err != nil {
		t.Fatalf("direct dial should win despite broken signal: %v", err)
	}
	defer func() { _ = ds.Close() }()

	select {
	case ls := <-accepted:
		defer func() { _ = ls.Close() }()
	case <-ctx.Done():
		t.Fatalf("listener accept timed out")
	}
}

// TestLinkBroadcastWrongSecretIgnored 验证局域网广播发现时，HMAC secret 不匹配的回复会被丢弃，不会误连错误节点。
func TestLinkBroadcastWrongSecretIgnored(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	bcastPort := pickFreeUDPPort(t)
	listener := newTestLink(t, Config{
		PeerID:        "bcast-ws-l-" + randHex(3),
		Secret:        "secret-alpha",
		Proto:         "quic",
		BroadcastPort: bcastPort,
	})
	go func() { _ = listener.Start(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if listener.Addr() != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if listener.Addr() == "" {
		t.Fatalf("listener Addr() stayed empty")
	}

	dialer := newTestLink(t, Config{
		PeerID:        "bcast-ws-d-" + randHex(3),
		Secret:        "secret-beta",
		Proto:         "quic",
		BroadcastPort: bcastPort,
	})
	ds, err := dialer.Dial(ctx, listener.cfg.PeerID, DialOptions{
		Timeout: 1500 * time.Millisecond,
	})
	if err == nil {
		_ = ds.Close()
		t.Fatal("broadcast dial succeeded despite mismatched secret")
	}
}
