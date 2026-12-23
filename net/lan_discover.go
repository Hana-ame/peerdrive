// lan_discover.go：局域网 UDP 广播发现与应答（免信令、零配置发现同网段节点）。
//
// 协议（单包 JSON，<= 512B）：
//   - 探测（广播/单播）：{"t":"q","want":"<peerID>","proto":"quic","nonce":"<16hex>"}
//   - 应答（单播回源）：{"t":"a","node":"<peerID>","proto":"quic","port":<udpPort>,"nonce":"<16hex>","auth":"<optional>"}
//
// 拨号端直接用 ReadFromUDP 的源 IP + 应答中的 port 拼出可达地址，天然规避服务端多网卡抓错 IP 和随机端口问题。
package net

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	stdnet "net"
	"strconv"
	"time"
)

const (
	// DefaultBroadcastPort 是局域网 UDP 广播发现的默认监听/探测端口。
	DefaultBroadcastPort = 7461
	lanDiscoverTimeout   = 1500 * time.Millisecond
	lanReprobeDelay      = 350 * time.Millisecond
	lanPacketMax         = 512
)

type lanMsg struct {
	Type  string `json:"t"`               // "q" | "a"
	Want  string `json:"want,omitempty"`  // 目标 peerID
	Node  string `json:"node,omitempty"`  // 应答方 peerID
	Proto string `json:"proto,omitempty"` // "quic" | "hy2"
	Port  int    `json:"port,omitempty"`  // 应答方直连 UDP 端口
	Nonce string `json:"nonce,omitempty"`
	Auth  string `json:"auth,omitempty"` // secret 非空时的 HMAC 摘要
}

func lanAnswerAuth(secret, node, nonce string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("p2pdrive/lan/v1:"))
	mac.Write([]byte(node))
	mac.Write([]byte(":"))
	mac.Write([]byte(nonce))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func (l *Link) broadcastPort(override int) int {
	if override > 0 {
		return override
	}
	if l.cfg.BroadcastPort > 0 {
		return l.cfg.BroadcastPort
	}
	return DefaultBroadcastPort
}

// broadcastTargets 枚举本机所有活跃网段的定向广播地址，以及受限广播 255.255.255.255 与本机回环 127.0.0.1。
func broadcastTargets(port int) []*stdnet.UDPAddr {
	var out []*stdnet.UDPAddr
	seen := make(map[string]struct{})
	add := func(ip stdnet.IP) {
		if ip == nil {
			return
		}
		a := &stdnet.UDPAddr{IP: ip, Port: port}
		k := a.String()
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		out = append(out, a)
	}

	if ifaces, err := stdnet.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.Flags&stdnet.FlagUp == 0 || iface.Flags&stdnet.FlagLoopback != 0 {
				continue
			}
			if iface.Flags&stdnet.FlagBroadcast == 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipn, ok := a.(*stdnet.IPNet)
				if !ok {
					continue
				}
				ip4 := ipn.IP.To4()
				if ip4 == nil || ip4.IsLoopback() || len(ipn.Mask) != stdnet.IPv4len {
					continue
				}
				// 跳过 /32 主机路由
				if ipn.Mask[0] == 255 && ipn.Mask[1] == 255 && ipn.Mask[2] == 255 && ipn.Mask[3] == 255 {
					continue
				}
				bcast := make(stdnet.IP, stdnet.IPv4len)
				for i := 0; i < stdnet.IPv4len; i++ {
					bcast[i] = ip4[i] | ^ipn.Mask[i]
				}
				add(bcast)
			}
		}
	}
	add(stdnet.IPv4bcast)
	add(stdnet.IPv4(127, 0, 0, 1))
	return out
}

// runBroadcastResponder 在局域网发现端口上监听探测包，匹配本节点 peerID 时单播回复当前直连 UDP 端口。
// 端口被本机其他实例占用时仅记录日志并退出，不阻塞节点启动。
func (l *Link) runBroadcastResponder(ctx context.Context) {
	if l.proto == "classic" || l.cfg.DisableBroadcast || l.cfg.PeerID == "" {
		return
	}
	port := l.broadcastPort(0)
	conn, err := stdnet.ListenUDP("udp4", &stdnet.UDPAddr{IP: stdnet.IPv4zero, Port: port})
	if err != nil {
		l.log.Warn("net: lan broadcast responder listen failed", "port", port, "err", err)
		return
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-l.closing:
		case <-done:
			return
		}
		_ = conn.Close()
	}()
	defer func() {
		close(done)
		_ = conn.Close()
	}()

	buf := make([]byte, lanPacketMax)
	for {
		n, raddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		var q lanMsg
		if err := json.Unmarshal(buf[:n], &q); err != nil {
			continue
		}
		if q.Type != "q" || q.Want != l.cfg.PeerID || q.Nonce == "" {
			continue
		}
		if q.Proto != "" && q.Proto != l.proto {
			continue
		}
		dp := l.directPort()
		if dp <= 0 {
			continue
		}
		ans := lanMsg{
			Type:  "a",
			Node:  l.cfg.PeerID,
			Proto: l.proto,
			Port:  dp,
			Nonce: q.Nonce,
		}
		if l.cfg.Secret != "" {
			ans.Auth = lanAnswerAuth(l.cfg.Secret, l.cfg.PeerID, q.Nonce)
		}
		b, err := json.Marshal(ans)
		if err != nil {
			continue
		}
		_, _ = conn.WriteToUDP(b, raddr)
	}
}

// discoverLAN 向所有局域网广播地址发送探测包，并将收到的可达地址（源IP:port）实时写入 found。
func discoverLAN(ctx context.Context, peerID, proto, secret string, port int, found chan<- string) {
	if peerID == "" || proto == "classic" || port <= 0 {
		return
	}
	conn, err := stdnet.ListenUDP("udp4", &stdnet.UDPAddr{IP: stdnet.IPv4zero, Port: 0})
	if err != nil {
		return
	}
	dctx, cancel := context.WithTimeout(ctx, lanDiscoverTimeout)
	defer cancel()

	done := make(chan struct{})
	go func() {
		select {
		case <-dctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	defer func() {
		close(done)
		_ = conn.Close()
	}()

	nonce := randHex(8)
	payload, err := json.Marshal(lanMsg{
		Type:  "q",
		Want:  peerID,
		Proto: proto,
		Nonce: nonce,
	})
	if err != nil {
		return
	}
	targets := broadcastTargets(port)
	sendAll := func() {
		for _, t := range targets {
			_, _ = conn.WriteToUDP(payload, t)
		}
	}
	sendAll()
	go func() {
		t := time.NewTimer(lanReprobeDelay)
		defer t.Stop()
		select {
		case <-t.C:
			sendAll()
		case <-dctx.Done():
		}
	}()

	buf := make([]byte, lanPacketMax)
	for {
		n, raddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		var a lanMsg
		if err := json.Unmarshal(buf[:n], &a); err != nil {
			continue
		}
		if a.Type != "a" || a.Node != peerID || a.Nonce != nonce || a.Proto != proto {
			continue
		}
		if a.Port <= 0 || a.Port > 65535 {
			continue
		}
		if secret != "" {
			wantAuth := lanAnswerAuth(secret, peerID, nonce)
			if subtle.ConstantTimeCompare([]byte(a.Auth), []byte(wantAuth)) != 1 {
				continue
			}
		}
		addr := stdnet.JoinHostPort(raddr.IP.String(), strconv.Itoa(a.Port))
		select {
		case found <- addr:
		case <-dctx.Done():
			return
		}
	}
}
