// copied-from Hana-ame/p2ptun@e4e516f netfix.go (MIT License, Copyright (c) 2026 Hana-ame)
//
// 1214 只保留「网络指纹变化 → 触发信令重连」这一件事：
//   - localNetworkFingerprint：本机非回环网卡 IP 指纹（Wi-Fi ↔ 4G/5G 切换、VPN 开关时变化）；
//   - watchNetworkChanges：定期比对指纹，变了就回调 onChange。
//
// p2ptun 的 DNS 探测 / 代理回退 / CA 路径（Termux 专属）按需删减，不在这里。
package net

import (
	stdnet "net"
	"sort"
	"strings"
	"time"
)

// localNetworkFingerprint 返回当前本机非回环网卡 IP 指纹（排序后 "iface=ip;..."）。
func localNetworkFingerprint() string {
	ifaces, err := stdnet.Interfaces()
	if err != nil {
		return ""
	}
	var ips []string
	for _, iface := range ifaces {
		if iface.Flags&stdnet.FlagUp == 0 || iface.Flags&stdnet.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(iface.Name)
		if strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "br-") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip stdnet.IP
			switch v := a.(type) {
			case *stdnet.IPNet:
				ip = v.IP
			case *stdnet.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			ips = append(ips, iface.Name+"="+ip.String())
		}
	}
	sort.Strings(ips)
	return strings.Join(ips, ";")
}

// watchNetworkChanges 每 interval 检查一次网络指纹；发生变化时回调 onChange(oldFP, newFP)。
// stop 关闭即退出。
func watchNetworkChanges(stop <-chan struct{}, interval time.Duration, onChange func(oldFP, newFP string)) {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	lastFP := localNetworkFingerprint()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			curFP := localNetworkFingerprint()
			switch {
			case curFP != "" && lastFP != "" && curFP != lastFP:
				old := lastFP
				lastFP = curFP
				if onChange != nil {
					onChange(old, curFP)
				}
			case curFP != "" && lastFP == "":
				lastFP = curFP
			}
		}
	}
}
