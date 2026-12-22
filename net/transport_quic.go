// copied-from Hana-ame/p2ptun@e4e516f quic_transport.go + native_udp.go runNativeQUIC* (MIT License, Copyright (c) 2026 Hana-ame)
//
// 改造要点：
//   - 只做 peerdrive 的 quic 承载：quic-go 跑在 icePacketConn（或直连 UDP）上；
//   - ALPN 由 secret 派生（quicSecretALPN），空 secret 用固定串；TLS 1.3 自签证书由本 Link 自己生成（不放包级全局）；
//   - 去掉 dc-quic（DataChannel 上的 QUIC）与 TCP 隧道转发；Session 直接暴露 QUIC 流。
package net

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	stdnet "net"
	"sync"
	"time"

	quic "github.com/quic-go/quic-go"
)

// quicSecretALPN 派生本会话的 ALPN："p2pd-" + hex(sha256("p2pdrive-quic-alpn:"+secret))[:16]。
// 空 secret 也会得到一个确定的固定串（双方一致即可握手）。
func quicSecretALPN(secret string) string {
	h := sha256.Sum256([]byte("p2pdrive-quic-alpn:" + secret))
	return "p2pd-" + hex.EncodeToString(h[:8])
}

// generateSelfSignedCert 生成 quic / hy2 数据面用的 TLS 1.3 自签证书（ECDSA P-256）。
func generateSelfSignedCert() (tls.Certificate, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "p2pd"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, nil
}

// quicServerTLS 返回服务端 TLS 配置（ALPN = quicSecretALPN(secret)）。
func quicServerTLS(cert tls.Certificate, secret string) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{quicSecretALPN(secret)},
	}
}

// quicClientTLS 返回客户端 TLS 配置：自签证书 + InsecureSkipVerify，身份由 ALPN(secret) 验。
func quicClientTLS(secret string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
		NextProtos:         []string{quicSecretALPN(secret)},
	}
}

func defaultQUICConfig() *quic.Config {
	return &quic.Config{
		MaxIdleTimeout:                 45 * time.Second,
		KeepAlivePeriod:                10 * time.Second,
		DisablePathMTUDiscovery:        true,
		InitialPacketSize:              1200,
		MaxIncomingStreams:             1000,
		InitialStreamReceiveWindow:     4 << 20,
		MaxStreamReceiveWindow:         16 << 20,
		InitialConnectionReceiveWindow: 8 << 20,
		MaxConnectionReceiveWindow:     32 << 20,
	}
}

// quicClient 在 pConn 上拨一条 QUIC 连接到 addr。
// ICE 路径传 pConn.LocalAddr()（icePacketConn 的 WriteTo 忽略地址）；
// 直连路径传对端 UDP 地址（pConn 是未 connect 的 *net.UDPConn，quic-go 用 WriteMsgUDP 发）。
func quicClient(ctx context.Context, pConn stdnet.PacketConn, addr stdnet.Addr, secret string) (*quic.Transport, *quic.Conn, error) {
	tr := &quic.Transport{Conn: pConn}
	qc, err := tr.Dial(ctx, addr, quicClientTLS(secret), defaultQUICConfig())
	if err != nil {
		_ = tr.Close()
		return nil, nil, err
	}
	return tr, qc, nil
}

// quicServer 在 pConn 上监听并接受一条 QUIC 连接（一次会话一条）。
func quicServer(ctx context.Context, pConn stdnet.PacketConn, cert tls.Certificate, secret string) (*quic.Transport, *quic.Conn, error) {
	tr := &quic.Transport{Conn: pConn}
	ln, err := tr.Listen(quicServerTLS(cert, secret), defaultQUICConfig())
	if err != nil {
		_ = tr.Close()
		return nil, nil, err
	}
	qc, err := ln.Accept(ctx)
	_ = ln.Close()
	if err != nil {
		_ = tr.Close()
		return nil, nil, err
	}
	return tr, qc, nil
}

// quicSession 是 quic 承载的 Session（多路流直接是 QUIC 流）。
type quicSession struct {
	peerID  string
	meta    string
	qc      *quic.Conn
	tr      *quic.Transport
	release func()
	done    chan struct{}
	once    sync.Once
}

var _ Session = (*quicSession)(nil)

func newQUICSession(peerID, meta string, qc *quic.Conn, tr *quic.Transport, release func()) *quicSession {
	s := &quicSession{
		peerID:  peerID,
		meta:    meta,
		qc:      qc,
		tr:      tr,
		release: release,
		done:    make(chan struct{}),
	}
	go func() {
		<-qc.Context().Done()
		s.finish()
	}()
	return s
}

func (s *quicSession) PeerID() string        { return s.peerID }
func (s *quicSession) Proto() string         { return "quic" }
func (s *quicSession) OfferMeta() string     { return s.meta }
func (s *quicSession) Done() <-chan struct{} { return s.done }

func (s *quicSession) finish() {
	s.once.Do(func() {
		close(s.done)
		if s.release != nil {
			s.release()
		}
	})
}

func (s *quicSession) Close() error {
	s.once.Do(func() {
		close(s.done)
		_ = s.qc.CloseWithError(0, "closed")
		if s.tr != nil {
			_ = s.tr.Close()
		}
		if s.release != nil {
			s.release()
		}
	})
	return nil
}

// OpenStream 打开一条 QUIC 流。注意 quic-go 的流是懒打开的：对端只有在收到该流首字节后，
// AcceptStream 才会返回它（调用方先写数据 / 并发写，不要等对端 Accept 后再写）。
func (s *quicSession) OpenStream(ctx context.Context) (Stream, error) {
	select {
	case <-s.done:
		return nil, stdnet.ErrClosed
	default:
	}
	return s.qc.OpenStreamSync(ctx)
}

func (s *quicSession) AcceptStream() (Stream, error) {
	select {
	case <-s.done:
		return nil, stdnet.ErrClosed
	default:
	}
	st, err := s.qc.AcceptStream(context.Background())
	if err != nil {
		return nil, err
	}
	return st, nil
}
