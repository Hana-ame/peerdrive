package identity

import (
	"net/url"

	"github.com/Hana-ame/peerdrive/core"
)

// Invite 是邀请 URI 解析后的结构。
type Invite struct {
	NodeID string // 32 hex
	Signal string // 可选，信令地址
	Token  string // 可选，share token
	Direct string // 可选，host:port 直连地址
}

// String 编码为 p2pdrive://<nodeID>?s=...&t=...&d=...；无 query 时不带 ?。
func (i Invite) String() string {
	u := url.URL{Scheme: "p2pdrive", Host: i.NodeID}
	q := url.Values{}
	if i.Signal != "" {
		q.Set("s", i.Signal)
	}
	if i.Token != "" {
		q.Set("t", i.Token)
	}
	if i.Direct != "" {
		q.Set("d", i.Direct)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// ParseInvite 解析 p2pdrive:// URI；校验 scheme / nodeID 格式 / 端口 / path，字段经 URL 解码。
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
	return Invite{
		NodeID: host,
		Signal: q.Get("s"),
		Token:  q.Get("t"),
		Direct: q.Get("d"),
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
