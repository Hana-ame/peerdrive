// Package net 是 1214 的会话与多路流层：PeerJS 兼容 WS 信令、pion/ice 打洞、
// quic / hy2 / classic 三种承载、流复用与重连。不含任何网盘语义。
//
// D0 冻结了 Stream / Session / Config / DialOptions / Event 的签名；
// Link 的实现（*Link + New/Start/Accept/Dial/Addr/Addrs/Close）由 Lane A 在 link.go 交付：
//
//	func New(cfg Config) (*Link, error)
//	func (l *Link) Start(ctx context.Context) error
//	func (l *Link) Accept(ctx context.Context) (Session, error)
//	func (l *Link) Dial(ctx context.Context, peerID string, o DialOptions) (Session, error)
//	func (l *Link) Addr() string
//	func (l *Link) Addrs() []string
//	func (l *Link) Close() error
package net

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"time"
)

// Stream 是一条有序双向字节流（一条流 = 一个请求）。
type Stream interface {
	io.ReadWriteCloser
	SetDeadline(t time.Time) error
	SetReadDeadline(t time.Time) error
	SetWriteDeadline(t time.Time) error
}

// Session 是和一个 peer 的一条已建立会话（多路流复用其上）。
type Session interface {
	PeerID() string
	Proto() string                                  // "quic" | "hy2" | "classic"
	OfferMeta() string                              // 建立时对端带来的 OFFER metadata（identity 校验用）
	OpenStream(ctx context.Context) (Stream, error) // dialer 侧
	AcceptStream() (Stream, error)                  // listener 侧
	Close() error
	Done() <-chan struct{}
}

// Config 是 Link 的构造参数。
type Config struct {
	PeerID           string                       // 信令 id；节点 = nodeID
	Secret           string                       // 节点级 PSK；空 = 不校验
	Signal           string                       // broker URL；空 = 只支持 Direct / 局域网广播
	Proto            string                       // "quic"(默认) | "hy2" | "classic"
	Bandwidth        int                          // hy2 用的 Mbps；Proto!="hy2" 忽略
	ListenAddr       string                       // UDP 绑定，默认 ":0"
	DirectAddr       string                       // 对外宣告的 host:port（支持逗号分隔多地址），默认自动探测全部可用网卡
	STUN             []string                     // 默认公共 STUN 列表
	MaxPeers         int                          // 默认 16
	DisableBroadcast bool                         // true = 禁用局域网 UDP 广播发现/应答
	BroadcastPort    int                          // 局域网广播发现 UDP 端口；0 = DefaultBroadcastPort (7461)
	Authorize        func(offerMeta string) error // 注入：identity.Gate.CheckOffer；nil 时退化为 Secret 比对
	OnEvent          func(Event)
	Logger           *slog.Logger

	// Cert 是节点身份绑定的 Ed25519 自签 TLS 证书（identity.Key.TLSCertificate 签发）：
	// quic/hy2 服务端用它做 TLS 证书，classic 用它签 DTLS 指纹绑定。客户端校验证书公钥派生
	// 的 nodeID 必须等于拨号目标的 peerID。
	// 为 nil 时 New 生成一张临时随机 Ed25519 证书，并令 PeerID = 该临时身份的 nodeID。
	Cert *tls.Certificate
}

// Event 是 Link 通过 OnEvent 上报的会话事件。
type Event struct {
	Type   string // "session.up" | "session.down"
	PeerID string
	Proto  string
	Err    string
}

// DialOptions 覆盖 Config 中与拨号相关的项。
type DialOptions struct {
	Signal           string        // 覆盖 Config.Signal
	Proto            string        // 覆盖 Config.Proto
	Secret           string        // 覆盖 Config.Secret
	Direct           string        // 可选单个直连候选 host:port（兼容旧调用方，与 Directs 合并并发拨号）
	Directs          []string      // 可选多个直连候选 host:port（对应重复 d= 参数），全部并发拨号，失败自动回退信令
	DisableBroadcast bool          // true = 本次拨号不发局域网 UDP 广播探测
	BroadcastPort    int           // 覆盖局域网广播发现 UDP 端口；0 = Link 配置或 DefaultBroadcastPort
	Timeout          time.Duration // 默认 20s
}
