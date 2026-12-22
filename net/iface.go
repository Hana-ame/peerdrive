// Package net 是 1214 的会话与多路流层：PeerJS 兼容 WS 信令、pion/ice 打洞、
// quic / hy2 / classic 三种承载、流复用与重连。不含任何网盘语义。
//
// D0 冻结了 Stream / Session / Config / DialOptions / Event 的签名；
// Link 的实现（*Link + New/Start/Accept/Dial/Addr/Close）由 Lane A 在 link.go 交付：
//
//	func New(cfg Config) (*Link, error)
//	func (l *Link) Start(ctx context.Context) error
//	func (l *Link) Accept(ctx context.Context) (Session, error)
//	func (l *Link) Dial(ctx context.Context, peerID string, o DialOptions) (Session, error)
//	func (l *Link) Addr() string
//	func (l *Link) Close() error
package net

import (
	"context"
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
	PeerID     string                       // 信令 id；节点 = nodeID
	Secret     string                       // 节点级 PSK；空 = 不校验
	Signal     string                       // broker URL；空 = 只支持 Direct
	Proto      string                       // "quic"(默认) | "hy2" | "classic"
	Bandwidth  int                          // hy2 用的 Mbps；Proto!="hy2" 忽略
	ListenAddr string                       // UDP 绑定，默认 ":0"
	DirectAddr string                       // 对外宣告的 host:port，默认自动探测
	STUN       []string                     // 默认公共 STUN 列表
	MaxPeers   int                          // 默认 16
	Authorize  func(offerMeta string) error // 注入：identity.Gate.CheckOffer；nil 时退化为 Secret 比对
	OnEvent    func(Event)
	Logger     *slog.Logger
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
	Signal  string        // 覆盖 Config.Signal
	Proto   string        // 覆盖 Config.Proto
	Secret  string        // 覆盖 Config.Secret
	Direct  string        // 非空 = 免信令直连 host:port（只支持 quic/hy2）
	Timeout time.Duration // 默认 20s
}
