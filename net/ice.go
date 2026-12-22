// copied-from Hana-ame/p2ptun@e4e516f native_udp.go (MIT License, Copyright (c) 2026 Hana-ame)
//
// 改造要点：
//   - 只保留 ICE agent 构建与 icePacketConn（把 *ice.Conn 适配成 net.PacketConn，给 QUIC / hy2 跑在上面）；
//   - 去掉全局统计 / 端口范围 / 1:1 NAT / TCP 隧道转发等 p2ptun 专有逻辑。
package net

import (
	stdnet "net"
	"strings"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/stun/v3"
)

// defaultSTUNList 是 Config.STUN 为 nil 时用的公共 STUN 列表（逗号分隔）。
const defaultSTUNList = "stun:stun.cloudflare.com:3478,stun:stun.l.google.com:19302,stun:stun.miwifi.com:3478,stun:stun.qq.com:3478"

func parseStunURIs(stuns []string) []*stun.URI {
	var uris []*stun.URI
	for _, raw := range stuns {
		if u, err := stun.ParseURI(raw); err == nil {
			uris = append(uris, u)
		}
	}
	return uris
}

// buildICEAgent 建一个带 STUN、host + srflx 候选（含回环，便于本机/CI 合约测试）的 ICE agent。
func buildICEAgent(stuns []string) (*ice.Agent, error) {
	return ice.NewAgent(&ice.AgentConfig{
		Urls:            parseStunURIs(stuns),
		NetworkTypes:    []ice.NetworkType{ice.NetworkTypeUDP4, ice.NetworkTypeUDP6},
		IncludeLoopback: true,
	})
}

// icePacketConn 把 *ice.Conn 适配成 net.PacketConn，供 quic-go / hysteria core 跑在 ICE 打洞出来的 UDP 上。
type icePacketConn struct {
	conn *ice.Conn
}

var _ stdnet.PacketConn = (*icePacketConn)(nil)

func (c *icePacketConn) ReadFrom(p []byte) (int, stdnet.Addr, error) {
	n, err := c.conn.Read(p)
	if err != nil {
		return 0, nil, err
	}
	return n, c.conn.RemoteAddr(), nil
}

func (c *icePacketConn) WriteTo(p []byte, _ stdnet.Addr) (int, error) {
	// ICE 连接是点对点的，地址忽略（p2ptun 同款）。
	return c.conn.Write(p)
}

func (c *icePacketConn) Close() error                       { return c.conn.Close() }
func (c *icePacketConn) LocalAddr() stdnet.Addr             { return c.conn.LocalAddr() }
func (c *icePacketConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *icePacketConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *icePacketConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }

// splitList 把逗号分隔的列表拆成去空白、去空项、保序的切片。
func splitList(csv string) []string {
	parts := strings.Split(csv, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
