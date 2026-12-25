// copied-from Hana-ame/p2ptun@e4e516f native_udp.go runNativeHy2* / hy2Auth / hy2ConnFactory (MIT License, Copyright (c) 2026 Hana-ame)
//
// 改造要点：
//   - 只做 peerdrive 的 hy2 承载（hysteria core v2，Brutal CC = Bandwidth Mbps）；
//   - p2ptun 的 Outbound 把流接到一个 TCP 目标；这里 Outbound 把流交回会话（net.Pipe 两端），
//     即 hy2 流就是 net.Stream；
//   - 鉴权：Authenticator 比对 secret（常量时间）；客户端 Auth = secret。
package net

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	stdnet "net"
	"sync"

	hyClient "github.com/apernet/hysteria/core/v2/client"
	hyServer "github.com/apernet/hysteria/core/v2/server"
)

// hy2ConnFactory 把一个已有的 net.PacketConn（icePacketConn / 直连 UDP）交给 hysteria 客户端。
type hy2ConnFactory struct {
	conn stdnet.PacketConn
}

func (f *hy2ConnFactory) New(stdnet.Addr) (stdnet.PacketConn, error) {
	return f.conn, nil
}

// hy2Auth 用节点 secret 比对 hysteria 客户端口令；onAuth 可选（直连监听用它按需建 session）。
type hy2Auth struct {
	secret string
	onAuth func(stdnet.Addr)
}

func (a *hy2Auth) Authenticate(addr stdnet.Addr, auth string, _ uint64) (bool, string) {
	if subtle.ConstantTimeCompare([]byte(auth), []byte(a.secret)) == 1 {
		if a.onAuth != nil {
			a.onAuth(addr)
		}
		return true, "p2pd"
	}
	return false, ""
}

// hy2Outbound 把服务端接受的每条 hy2 流变成一条 Stream 塞进 inbox。
type hy2Outbound struct {
	inbox chan Stream
}

func (o *hy2Outbound) TCP(*hyServer.RequestInfo, string) (stdnet.Conn, error) {
	a, b := stdnet.Pipe()
	select {
	case o.inbox <- netConnStream{b}:
		return a, nil
	default:
		_ = a.Close()
		_ = b.Close()
		return nil, errors.New("net: hy2 stream queue full")
	}
}

func (o *hy2Outbound) UDP(*hyServer.RequestInfo, string) (hyServer.UDPConn, error) {
	return nil, errors.New("net: hy2 udp unsupported")
}

func (o *hy2Outbound) CheckUDP(*hyServer.RequestInfo, string) error {
	return errors.New("net: hy2 udp unsupported")
}

// hy2Dial 在 pConn 上建 hysteria v2 客户端（BandwidthConfig = Brutal，单位 byte/s）。
// expect 非空时要求服务端 TLS 证书的 Ed25519 公钥派生 nodeID == expect（同 quic 的 verifyPeerCert）。
func hy2Dial(pConn stdnet.PacketConn, serverAddr stdnet.Addr, secret string, bwMbps int, expect string) (hyClient.Client, error) {
	bw := uint64(bwMbps) * 1024 * 1024 / 8
	cli, _, err := hyClient.NewClient(&hyClient.Config{
		ConnFactory: &hy2ConnFactory{conn: pConn},
		ServerAddr:  serverAddr,
		Auth:        secret,
		TLSConfig: hyClient.TLSConfig{
			InsecureSkipVerify:    true, // 由 VerifyPeerCertificate 按节点身份校验自签证书
			VerifyPeerCertificate: verifyPeerCert(expect),
		},
		BandwidthConfig: hyClient.BandwidthConfig{MaxTx: bw, MaxRx: bw},
		// 关掉 Chrome 指纹伪装：parrot 的 uTLS ClientHello 的 signature_algorithms 不含 Ed25519，
		// 无法验证节点 Ed25519 自签证书（服务端会回 handshake_failure）。关掉后走 Go 原生 ClientHello，
		// 既支持 Ed25519 证书又能按 nodeID 校验对端身份。
		QUICConfig: hyClient.QUICConfig{DisableChromeParrot: true},
		FastOpen:   true,
	})
	if err != nil {
		return nil, err
	}
	return cli, nil
}

// hy2NewServer 在 pConn 上建 hysteria v2 服务端；流走 outbound → inbox。
// onAuth 非 nil 时每个通过口令校验的客户端都会回调（直连监听据此按需创建 session，避免启动即塞入幽灵会话）。
func hy2NewServer(pConn stdnet.PacketConn, cert tls.Certificate, secret string, bwMbps int, inbox chan Stream, onAuth func(stdnet.Addr)) (hyServer.Server, error) {
	bw := uint64(bwMbps) * 1024 * 1024 / 8
	return hyServer.NewServer(&hyServer.Config{
		Conn:            pConn,
		TLSConfig:       hyServer.TLSConfig{Certificates: []tls.Certificate{cert}},
		Authenticator:   &hy2Auth{secret: secret, onAuth: onAuth},
		Outbound:        &hy2Outbound{inbox: inbox},
		BandwidthConfig: hyServer.BandwidthConfig{MaxTx: bw, MaxRx: bw},
		DisableUDP:      true,
	})
}

// hy2Session 是 hy2 承载的 Session。
//   - dialer 侧：cli != nil，OpenStream 走 cli.TCP；AcceptStream 不可用（hysteria 流只能客户端发起）。
//   - listener 侧：srv != nil，AcceptStream 从 inbox 取；OpenStream 返回错误。
type hy2Session struct {
	peerID    string
	meta      string
	cli       hyClient.Client
	srv       hyServer.Server
	sharedSrv bool // true = directLoop 共享同一个 hyServer.Server，会话关闭时不关 srv
	inbox     chan Stream
	release   func()
	done      chan struct{}
	once      sync.Once
}

var _ Session = (*hy2Session)(nil)

func newHy2ClientSession(peerID, meta string, cli hyClient.Client, release func()) *hy2Session {
	return &hy2Session{
		peerID:  peerID,
		meta:    meta,
		cli:     cli,
		release: release,
		done:    make(chan struct{}),
	}
}

func newHy2ServerSession(peerID, meta string, srv hyServer.Server, inbox chan Stream, release func()) *hy2Session {
	s := &hy2Session{
		peerID:  peerID,
		meta:    meta,
		srv:     srv,
		inbox:   inbox,
		release: release,
		done:    make(chan struct{}),
	}
	go func() {
		_ = srv.Serve()
		s.finish()
	}()
	return s
}

func (s *hy2Session) PeerID() string        { return s.peerID }
func (s *hy2Session) Proto() string         { return "hy2" }
func (s *hy2Session) OfferMeta() string     { return s.meta }
func (s *hy2Session) Done() <-chan struct{} { return s.done }

func (s *hy2Session) finish() {
	s.once.Do(func() {
		close(s.done)
		if s.cli != nil {
			_ = s.cli.Close()
		}
		if s.srv != nil && !s.sharedSrv {
			_ = s.srv.Close()
		}
		if s.release != nil {
			s.release()
		}
	})
}

func (s *hy2Session) Close() error {
	s.finish()
	return nil
}

func (s *hy2Session) OpenStream(ctx context.Context) (Stream, error) {
	if s.cli == nil {
		return nil, errors.New("net: hy2 listener cannot open streams")
	}
	select {
	case <-s.done:
		return nil, stdnet.ErrClosed
	default:
	}
	type res struct {
		c   stdnet.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := s.cli.TCP("p2pd/stream")
		ch <- res{c, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		return netConnStream{r.c}, nil
	case <-ctx.Done():
		go func() {
			r := <-ch
			if r.c != nil {
				_ = r.c.Close()
			}
		}()
		return nil, ctx.Err()
	case <-s.done:
		return nil, stdnet.ErrClosed
	}
}

func (s *hy2Session) AcceptStream() (Stream, error) {
	select {
	case st := <-s.inbox:
		return st, nil
	case <-s.done:
		return nil, stdnet.ErrClosed
	}
}
