package identity

import (
	"net/url"
	"strings"

	"github.com/Hana-ame/peerdrive/core"
)

// Invite 是邀请 URI 解析后的结构。
// 支持多个重复的 d= 参数：Directs 保存全部直连候选地址，Direct 为首个地址（向后兼容）。
type Invite struct {
	NodeID  string   // 32 hex
	Signal  string   // 可选，信令地址
	Token   string   // 可选，share token
	Proto   string   // 可选，节点监听的传输协议：quic | hy2 | classic（对应 p= 参数；缺省视作 "quic"）
	Direct  string   // 可选，首个直连地址 host:port（兼容旧调用方）
	Directs []string // 可选，全部直连候选地址（对应重复的 d= 参数）
}

// ValidProto 报告 s 是否是已知传输协议名（quic | hy2 | classic）。
func ValidProto(s string) bool {
	switch s {
	case "quic", "hy2", "classic":
		return true
	}
	return false
}

// AllDirects 返回去重保序的全部直连候选地址（合并 Directs 与 Direct）。
func (i Invite) AllDirects() []string {
	var out []string
	seen := make(map[string]struct{}, len(i.Directs)+1)
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if len(i.Directs) > 0 {
		for _, d := range i.Directs {
			add(d)
		}
		add(i.Direct)
	} else {
		add(i.Direct)
	}
	return out
}

// String 编码为 p2pdrive://<nodeID>?s=...&t=...&d=...&d=...；无 query 时不带 ?。
func (i Invite) String() string {
	u := url.URL{Scheme: "p2pdrive", Host: i.NodeID}
	q := url.Values{}
	if i.Signal != "" {
		q.Set("s", i.Signal)
	}
	if i.Token != "" {
		q.Set("t", i.Token)
	}
	if i.Proto != "" {
		q.Set("p", i.Proto)
	}
	for _, d := range i.AllDirects() {
		q.Add("d", d)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// ParseInvite 解析 p2pdrive:// URI；校验 scheme / nodeID 格式 / 端口 / path，字段经 URL 解码。
// 重复的 d= 参数全部收入 Directs（保序去重），Direct 取首个地址。
func ParseInvite(uri string) (Invite, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return Invite{}, core.E(core.ErrBadRequest, "bad invite")
	}
	if u.Scheme != "p2pdrive" || u.User != nil || u.Port() != "" {
		return Invite{}, core.E(core.ErrBadRequest, "bad invite")
	}
	if u.Path != "" && u.Path != "/" {
		return Invite{}, core.E(core.ErrBadRequest, "bad invite")
	}
	host := u.Host
	if len(host) != 32 || !isLowerHex(host) {
		return Invite{}, core.E(core.ErrBadRequest, "bad invite")
	}
	q := u.Query()
	var directs []string
	if raw := q["d"]; len(raw) > 0 {
		seen := make(map[string]struct{}, len(raw))
		for _, v := range raw {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			directs = append(directs, v)
		}
	}
	firstDirect := ""
	if len(directs) > 0 {
		firstDirect = directs[0]
	}
	proto := strings.ToLower(strings.TrimSpace(q.Get("p")))
	if proto != "" && !ValidProto(proto) {
		return Invite{}, core.E(core.ErrBadRequest, "bad invite")
	}
	return Invite{
		NodeID:  host,
		Signal:  q.Get("s"),
		Token:   q.Get("t"),
		Proto:   proto,
		Direct:  firstDirect,
		Directs: directs,
	}, nil
}

// isLowerHex 报告 s 是否全部为小写 hex 字符。
func isLowerHex(s string) bool {
	for _, c := range s {
		if !('0' <= c && c <= '9') && !('a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}
