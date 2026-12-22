// copied-from Hana-ame/p2ptun@e4e516f peerjs.go (MIT License, Copyright (c) 2026 Hana-ame)
//
// 改造要点：
//   - 去全局状态（version / defaultBroker / ambientProxy / wsDialer），改为参数注入 + slog；
//   - 只保留 PeerJS 兼容 WS 客户端子集：OPEN / OFFER / ANSWER / CANDIDATE / LEAVE / HEARTBEAT；
//   - 不建 signalserver：信令是外部服务，本包只带客户端。
package net

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// PeerJS 云消息类型（peerjs-server src/enums.ts）。
const (
	pjOpen      = "OPEN"
	pjOffer     = "OFFER"
	pjAnswer    = "ANSWER"
	pjCandidate = "CANDIDATE"
	pjLeave     = "LEAVE"
	pjHeartbeat = "HEARTBEAT"
	pjError     = "ERROR"
	pjIDTaken   = "ID-TAKEN"

	wsHeartbeatInterval = 5 * time.Second
	wsReadTimeout       = 25 * time.Second
	wsWriteTimeout      = 10 * time.Second
)

var (
	errSignalingClosed = errors.New("net: signaling closed")
	errIDTaken         = errors.New("net: peer id already taken on signaling server")
)

// pjSDP 是 OFFER / ANSWER 里的 SDP 描述。
type pjSDP struct {
	Type string `json:"type"`
	SDP  string `json:"sdp"`
}

// pjIce 是 CANDIDATE 里的 ICE 候选（与 PeerJS / 浏览器 RTCIceCandidateInit 同形）。
type pjIce struct {
	Candidate        string `json:"candidate"`
	SDPMid           string `json:"sdpMid"`
	SDPMLineIndex    uint16 `json:"sdpMLineIndex"`
	UsernameFragment string `json:"usernameFragment"`
}

// pjSignal 是 OFFER / ANSWER / CANDIDATE / LEAVE 的 payload。
type pjSignal struct {
	SDP           pjSDP  `json:"sdp"`
	Type          string `json:"type"`
	ConnectionID  string `json:"connectionId"`
	Label         string `json:"label"`
	Metadata      string `json:"metadata"`
	Reliable      *bool  `json:"reliable"`
	Serialization string `json:"serialization"`
	Candidate     pjIce  `json:"candidate"`
}

// pjMessage 是线上信封：{type, src, dst, payload}；src 由 PeerJS 服务端注入，不是发送方填的。
type pjMessage struct {
	Type    string          `json:"type"`
	Src     string          `json:"src,omitempty"`
	Dst     string          `json:"dst,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// signalingClient 是一条已注册到 PeerJS 兼容信令服务的 WS 连接。
type signalingClient struct {
	ws     *websocket.Conn
	broker string
	id     string

	onSignal func(msgType, src string, sig pjSignal)
	log      *slog.Logger

	mu        sync.Mutex
	closed    bool
	done      chan struct{}
	closeOnce sync.Once

	closeMu    sync.Mutex
	onClose    func(err error)
	notifyOnce sync.Once
}

// buildPeerJSURL 规范化 broker 地址并拼接 /peerjs 查询参数。
func buildPeerJSURL(broker, key, id, token string) string {
	b := strings.TrimSpace(broker)
	b = strings.TrimRight(b, "/")
	switch {
	case strings.HasPrefix(b, "https://"):
		b = "wss://" + strings.TrimPrefix(b, "https://")
	case strings.HasPrefix(b, "http://"):
		b = "ws://" + strings.TrimPrefix(b, "http://")
	case !strings.Contains(b, "://"):
		b = "wss://" + b
	}
	if !strings.HasSuffix(b, "/peerjs") {
		b = b + "/peerjs"
	}
	return b + "?key=" + url.QueryEscape(key) +
		"&id=" + url.QueryEscape(id) +
		"&token=" + url.QueryEscape(token) +
		"&version=1.5.2"
}

// dialSignaling 连 PeerJS 兼容 WS 信令并等到 OPEN 才返回；ctx 取消时立即打断握手。
func dialSignaling(ctx context.Context, broker, id, token string, onSignal func(msgType, src string, sig pjSignal), log *slog.Logger) (*signalingClient, error) {
	u := buildPeerJSURL(broker, "peerjs", id, token)

	h := http.Header{}
	h.Set("Origin", "https://peerjs.com")
	h.Set("User-Agent", "p2pdrive/0.1")

	d := &websocket.Dialer{
		HandshakeTimeout: 15 * time.Second,
		Proxy:            http.ProxyFromEnvironment,
	}
	ws, resp, err := d.DialContext(ctx, u, h)
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("dial %s: %v (http %d)", broker, err, resp.StatusCode)
		}
		return nil, fmt.Errorf("dial %s: %w", broker, err)
	}

	sc := &signalingClient{
		ws:       ws,
		broker:   broker,
		id:       id,
		onSignal: onSignal,
		log:      log,
		done:     make(chan struct{}),
	}

	// 等 OPEN 期间 ctx 取消也要能打断（否则要卡到 15s read deadline）。
	// 注意：返回前必须撤掉看门狗（defer stopWatch）——调用方拿到连接后会 cancel 本次拨号的 ctx，
	// 没撤掉的看门狗会把刚建好的 ws 关掉（表现为 Dial 立刻报 net: signaling closed）。
	// context.AfterFunc 的 stop 是确定性的：只要在 ctx 结束前调用，回调一定不会被执行。
	stopWatch := context.AfterFunc(ctx, func() { _ = ws.Close() })
	defer stopWatch()

	_ = ws.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		_, data, err := ws.ReadMessage()
		if err != nil {
			_ = ws.Close()
			return nil, fmt.Errorf("waiting OPEN from %s: %w", broker, err)
		}
		var m pjMessage
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		switch m.Type {
		case pjOpen:
			_ = ws.SetReadDeadline(time.Now().Add(wsReadTimeout))
			ws.SetPongHandler(func(string) error {
				_ = ws.SetReadDeadline(time.Now().Add(wsReadTimeout))
				return nil
			})
			ws.SetPingHandler(func(appData string) error {
				_ = ws.SetReadDeadline(time.Now().Add(wsReadTimeout))
				_ = ws.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(wsWriteTimeout))
				return nil
			})
			go sc.readLoop()
			go sc.heartbeatLoop()
			return sc, nil
		case pjIDTaken:
			_ = ws.Close()
			return nil, fmt.Errorf("%w: %s %s", errIDTaken, m.Type, string(m.Payload))
		case pjError:
			_ = ws.Close()
			if strings.Contains(strings.ToUpper(string(m.Payload)), "TAKEN") {
				return nil, fmt.Errorf("%w: %s %s", errIDTaken, m.Type, string(m.Payload))
			}
			return nil, fmt.Errorf("server refused: %s %s", m.Type, string(m.Payload))
		}
	}
}

// setOnClose 注册断线回调（dialSignaling 返回后再挂，避免闭包捕到未赋值的 sc）。
func (sc *signalingClient) setOnClose(fn func(err error)) {
	sc.closeMu.Lock()
	sc.onClose = fn
	sc.closeMu.Unlock()
}

func (sc *signalingClient) notifyClose(err error) {
	sc.notifyOnce.Do(func() {
		sc.closeMu.Lock()
		fn := sc.onClose
		sc.closeMu.Unlock()
		if fn != nil {
			fn(err)
		}
	})
}

func (sc *signalingClient) readLoop() {
	for {
		_, data, err := sc.ws.ReadMessage()
		if err != nil {
			sc.shutdown()
			sc.notifyClose(err)
			return
		}
		_ = sc.ws.SetReadDeadline(time.Now().Add(wsReadTimeout))
		var m pjMessage
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		switch m.Type {
		case pjOffer, pjAnswer, pjCandidate, pjLeave:
			var sig pjSignal
			if len(m.Payload) > 0 {
				if err := json.Unmarshal(m.Payload, &sig); err != nil {
					sc.warn("peerjs: bad payload", "src", m.Src, "type", m.Type, "err", err)
					continue
				}
			}
			if sc.onSignal != nil {
				sc.onSignal(m.Type, m.Src, sig)
			}
		case pjHeartbeat:
			// 服务端心跳 ack
		case pjError:
			sc.warn("peerjs: server error", "payload", string(m.Payload))
		}
	}
}

func (sc *signalingClient) heartbeatLoop() {
	t := time.NewTicker(wsHeartbeatInterval)
	defer t.Stop()
	for {
		select {
		case <-sc.done:
			return
		case <-t.C:
			// 同发 PeerJS 协议层 HEARTBEAT 与 WebSocket Ping，触发 PongHandler 刷新 ReadDeadline。
			if err := sc.send(pjHeartbeat, "", nil); err != nil {
				sc.shutdown()
				sc.notifyClose(err)
				return
			}
			sc.mu.Lock()
			if !sc.closed {
				_ = sc.ws.WriteControl(websocket.PingMessage, []byte("hb"), time.Now().Add(wsWriteTimeout))
			}
			sc.mu.Unlock()
		}
	}
}

func (sc *signalingClient) send(typ, dst string, payload any) error {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.closed {
		return errSignalingClosed
	}
	var b json.RawMessage
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		b = raw
	}
	m := pjMessage{Type: typ, Dst: dst, Payload: b}
	_ = sc.ws.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return sc.ws.WriteJSON(m)
}

// sendSignal 发 OFFER / ANSWER / CANDIDATE / LEAVE（payload = pjSignal）。
func (sc *signalingClient) sendSignal(typ, dst string, sig pjSignal) error {
	return sc.send(typ, dst, sig)
}

// sendLeave 主动通知对端会话结束，便于对端立即释放 PeerConnection。
func (sc *signalingClient) sendLeave(dst, connID string) {
	if dst == "" {
		return
	}
	_ = sc.sendSignal(pjLeave, dst, pjSignal{
		Type:         "data",
		ConnectionID: connID,
	})
}

func (sc *signalingClient) isClosed() bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.closed
}

func (sc *signalingClient) shutdown() {
	sc.mu.Lock()
	if sc.closed {
		sc.mu.Unlock()
		return
	}
	sc.closed = true
	_ = sc.ws.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
		time.Now().Add(500*time.Millisecond),
	)
	_ = sc.ws.Close()
	close(sc.done)
	sc.mu.Unlock()
}

func (sc *signalingClient) warn(msg string, args ...any) {
	if sc.log != nil {
		sc.log.Warn(msg, args...)
	}
}
