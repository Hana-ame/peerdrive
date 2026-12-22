// Package memnet 提供纯内存的 Session/Stream 实现（基于 net.Pipe），
// 给还没接真 net 的模块（rpc / transfer / api 的测试）当假传输。
package memnet

import (
	"context"
	"net"
	"sync"

	pnet "github.com/Hana-ame/peerdrive/net"
)

type session struct {
	peerID    string
	proto     string
	offerMeta string
	inbox     chan net.Conn
	done      chan struct{}
	peer      *session
	once      sync.Once
}

var _ pnet.Session = (*session)(nil)

// Pipe 返回一对已连通的内存 Session（client 与 server 两端）。
// client.OpenStream 写出的字节可从 server.AcceptStream 读回，反之亦然。
// 两端都填同一份 peerID / proto / offerMeta（仅测试用）。
func Pipe(peerID, proto, offerMeta string) (client, server pnet.Session) {
	c := &session{
		peerID:    peerID,
		proto:     proto,
		offerMeta: offerMeta,
		inbox:     make(chan net.Conn, 16),
		done:      make(chan struct{}),
	}
	s := &session{
		peerID:    peerID,
		proto:     proto,
		offerMeta: offerMeta,
		inbox:     make(chan net.Conn, 16),
		done:      make(chan struct{}),
	}
	c.peer = s
	s.peer = c
	return c, s
}

func (s *session) PeerID() string        { return s.peerID }
func (s *session) Proto() string         { return s.proto }
func (s *session) OfferMeta() string     { return s.offerMeta }
func (s *session) Done() <-chan struct{} { return s.done }

func (s *session) Close() error {
	s.once.Do(func() { close(s.done) })
	return nil
}

func (s *session) OpenStream(ctx context.Context) (pnet.Stream, error) {
	select {
	case <-s.done:
		return nil, net.ErrClosed
	case <-s.peer.done:
		return nil, net.ErrClosed
	default:
	}
	a, b := net.Pipe()
	if err := ctx.Err(); err != nil {
		_ = a.Close()
		_ = b.Close()
		return nil, err
	}
	select {
	case s.peer.inbox <- b:
		return a, nil
	case <-s.done:
		_ = a.Close()
		_ = b.Close()
		return nil, net.ErrClosed
	case <-s.peer.done:
		_ = a.Close()
		_ = b.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = a.Close()
		_ = b.Close()
		return nil, ctx.Err()
	}
}

func (s *session) AcceptStream() (pnet.Stream, error) {
	select {
	case c := <-s.inbox:
		return c, nil
	case <-s.done:
		return nil, net.ErrClosed
	}
}
