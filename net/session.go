// session.go：三种承载共用的会话零件——
//   - ctlChannel：把 "ctl" DataChannel 包成带队列、背压、打开通知的字节管（classic 复用为 frameSink）；
//   - ctlMsg / ctlSend / ctlRead：ctl 上的握手协商消息（{proto, ufrag, pwd, candidates}）；
//   - sdpState / rtcEntry：一个 WebRTC 尝试（dialer 或 listener）的 SDP/ICE 状态与失败信号；
//   - netConnStream：把 net.Conn（hysteria 流 / net.Pipe）适配成 Stream。
package net

import (
	"context"
	"encoding/json"
	"errors"
	stdnet "net"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

// ctlDataChannelLabel 是控制通道的 DataChannel label（dialer 在 createOffer 前建它）。
const ctlDataChannelLabel = "ctl"

// ctlMsg 是 ctl 通道上的握手协商消息。
// classic 握手的 init 还带身份绑定：ID=nodeID、PK=Ed25519 公钥(base64url)、
// Fp=DTLS 证书 sha256 指纹(hex)、Sig=签名（见 identity.go 的 dtlsBindText）。
type ctlMsg struct {
	Type      string `json:"type"` // "init" | "cand" | "cand_end" | "error"
	Proto     string `json:"proto,omitempty"`
	Bandwidth int    `json:"bandwidth,omitempty"` // Mbps（hy2 Brutal）
	Ufrag     string `json:"ufrag,omitempty"`
	Pwd       string `json:"pwd,omitempty"`
	Cand      string `json:"cand,omitempty"`
	Error     string `json:"error,omitempty"`
	ID        string `json:"id,omitempty"`
	PK        string `json:"pk,omitempty"`
	Fp        string `json:"fp,omitempty"`
	Sig       string `json:"sig,omitempty"`
}

// ctlChannel 包住 "ctl" DataChannel：消息队列 + 打开通知 + 发送背压。
// 协商阶段收到的是 JSON 控制消息；classic 协商完成后，同一个通道作为 9 字节帧字节管（frameSink）。
type ctlChannel struct {
	dc *webrtc.DataChannel

	msgCh     chan []byte
	openCh    chan struct{}
	openOnce  sync.Once
	closed    chan struct{}
	closeOnce sync.Once
	lowCh     chan struct{}
	sendMu    sync.Mutex
}

var _ frameSink = (*ctlChannel)(nil)

// newCtlChannel 立刻挂上回调，避免对端在 OnOpen 瞬间发的 "init" 因回调注册晚而丢失。
func newCtlChannel(dc *webrtc.DataChannel) *ctlChannel {
	c := &ctlChannel{
		dc:     dc,
		msgCh:  make(chan []byte, classicCtlQueue),
		openCh: make(chan struct{}),
		closed: make(chan struct{}),
		lowCh:  make(chan struct{}, 1),
	}
	dc.SetBufferedAmountLowThreshold(classicLowWater)
	dc.OnBufferedAmountLow(func() {
		select {
		case c.lowCh <- struct{}{}:
		default:
		}
	})
	if dc.ReadyState() == webrtc.DataChannelStateOpen {
		c.markOpen()
	}
	dc.OnOpen(c.markOpen)
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		cp := make([]byte, len(msg.Data))
		copy(cp, msg.Data)
		select {
		case c.msgCh <- cp:
		case <-c.closed:
		}
	})
	dc.OnClose(func() { _ = c.close() })
	dc.OnError(func(err error) { _ = c.close() })
	return c
}

func (c *ctlChannel) markOpen() {
	c.openOnce.Do(func() { close(c.openCh) })
}

// waitOpen 等到 DataChannel 打开；ctx 到期或通道关闭返回错误。
func (c *ctlChannel) waitOpen(ctx context.Context) error {
	select {
	case <-c.openCh:
		return nil
	case <-c.closed:
		return stdnet.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *ctlChannel) recv() <-chan []byte   { return c.msgCh }
func (c *ctlChannel) done() <-chan struct{} { return c.closed }

func (c *ctlChannel) close() error {
	c.closeOnce.Do(func() {
		close(c.closed)
		_ = c.dc.Close()
	})
	return nil
}

// sendRaw 发一条不参与背压的小消息（ctl 握手 JSON）。
func (c *ctlChannel) sendRaw(b []byte) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	select {
	case <-c.closed:
		return stdnet.ErrClosed
	default:
	}
	return c.dc.Send(b)
}

// sendFrame 组 9 字节帧并发送；只有 DATA 帧参与背压（控制帧卡在背压里会死锁整个接收路径）。
func (c *ctlChannel) sendFrame(typ byte, id uint32, payload []byte) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if typ == frameData {
		for c.dc.BufferedAmount() > classicHighWater {
			select {
			case <-c.lowCh:
				// OnBufferedAmountLow 是边沿触发：仍在阈值下时把令牌转给其它等待者。
				if c.dc.BufferedAmount() <= classicHighWater {
					select {
					case c.lowCh <- struct{}{}:
					default:
					}
				}
			case <-c.closed:
				return stdnet.ErrClosed
			case <-time.After(classicSendWait):
				go func() { _ = c.close() }()
				return errors.New("net: ctl channel send stuck")
			}
		}
	}
	select {
	case <-c.closed:
		return stdnet.ErrClosed
	default:
	}
	return c.dc.Send(packFrame(typ, id, payload))
}

// ctlSend 发一条 ctl 握手消息。
func ctlSend(ctl *ctlChannel, m ctlMsg) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return ctl.sendRaw(b)
}

// ctlRead 读一条 ctl 握手消息。
func ctlRead(ctx context.Context, ctl *ctlChannel) (ctlMsg, error) {
	var m ctlMsg
	select {
	case b, ok := <-ctl.recv():
		if !ok {
			return m, stdnet.ErrClosed
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return m, errors.New("net: bad ctl message")
		}
		return m, nil
	case <-ctl.done():
		return m, stdnet.ErrClosed
	case <-ctx.Done():
		return m, ctx.Err()
	}
}

// ---- SDP / ICE 候选缓冲 ----

// sdpState 缓冲远端 candidate，直到 setRemoteDescription 完成后再灌给 PeerConnection。
type sdpState struct {
	mu        sync.Mutex
	remoteSet bool
	pending   []webrtc.ICECandidateInit
}

func (s *sdpState) onCandidate(pc *webrtc.PeerConnection, init webrtc.ICECandidateInit) {
	if init.Candidate == "" {
		return
	}
	s.mu.Lock()
	if !s.remoteSet {
		s.pending = append(s.pending, init)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	_ = pc.AddICECandidate(init)
}

func (s *sdpState) onRemoteSet(pc *webrtc.PeerConnection) {
	s.mu.Lock()
	if s.remoteSet {
		s.mu.Unlock()
		return
	}
	s.remoteSet = true
	toAdd := s.pending
	s.pending = nil
	s.mu.Unlock()
	for _, c := range toAdd {
		if c.Candidate == "" {
			continue
		}
		_ = pc.AddICECandidate(c)
	}
}

func (s *sdpState) remoteLocked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.remoteSet
}

// rtcEntry 是一次 WebRTC 尝试（dialer 的拨号 / listener 收到 OFFER）的状态。
type rtcEntry struct {
	peer      string
	connID    string
	meta      string // 对端 OFFER metadata（只有 listener 侧有）
	metaProto string // OFFER metadata 里声明的 proto（listener 侧）
	pc        *webrtc.PeerConnection
	sdp       *sdpState

	answered   chan struct{}
	answerOnce sync.Once
	failCh     chan error
	failOnce   sync.Once
}

func newRTCEntry(peer, connID, meta, metaProto string, pc *webrtc.PeerConnection) *rtcEntry {
	return &rtcEntry{
		peer:      peer,
		connID:    connID,
		meta:      meta,
		metaProto: metaProto,
		pc:        pc,
		sdp:       &sdpState{},
		answered:  make(chan struct{}),
		failCh:    make(chan error, 1),
	}
}

func (e *rtcEntry) markAnswered() {
	e.answerOnce.Do(func() { close(e.answered) })
}

// fail 记录第一次失败原因（后来的忽略），唤醒在等 ANSWER / 握手的协程。
func (e *rtcEntry) fail(err error) {
	e.failOnce.Do(func() {
		select {
		case e.failCh <- err:
		default:
		}
	})
}

// ctlPump 把 ctl 通道上后续的 cand 消息喂给 ICE agent，直到 ctx 结束或通道关闭。
func (e *rtcEntry) ctlPump(ctx context.Context, ctl *ctlChannel, agent *ice.Agent) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ctl.done():
			return
		case b, ok := <-ctl.recv():
			if !ok {
				return
			}
			var m ctlMsg
			if json.Unmarshal(b, &m) != nil {
				continue
			}
			if m.Type == "cand" {
				if c, err := ice.UnmarshalCandidate(m.Cand); err == nil {
					_ = agent.AddRemoteCandidate(c)
				}
			}
		}
	}
}

func candToPJ(c webrtc.ICECandidateInit) pjIce {
	return pjIce{
		Candidate:        c.Candidate,
		SDPMid:           ptrStr(c.SDPMid),
		SDPMLineIndex:    ptrU16(c.SDPMLineIndex),
		UsernameFragment: ptrStr(c.UsernameFragment),
	}
}

func pjToCand(c pjIce) webrtc.ICECandidateInit {
	init := webrtc.ICECandidateInit{Candidate: c.Candidate}
	if c.SDPMid != "" {
		mid := c.SDPMid
		init.SDPMid = &mid
	}
	ml := c.SDPMLineIndex
	init.SDPMLineIndex = &ml
	if c.UsernameFragment != "" {
		ufrag := c.UsernameFragment
		init.UsernameFragment = &ufrag
	}
	return init
}

func ptrStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func ptrU16(p *uint16) uint16 {
	if p == nil {
		return 0
	}
	return *p
}

// netConnStream 把 net.Conn（hysteria 的流 / net.Pipe）适配成 Stream。
type netConnStream struct {
	stdnet.Conn
}

var _ Stream = netConnStream{}
