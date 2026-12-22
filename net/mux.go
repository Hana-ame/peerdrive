// copied-from Hana-ame/p2ptun@e4e516f bridge.go (MIT License, Copyright (c) 2026 Hana-ame)
//
// 改造要点：
//   - p2ptun 把 TCP 连接接到帧流上；这里反过来——帧流直接变成 net.Stream（classic 承载），
//     不再碰 TCP；
//   - 9 字节帧头不变：[type:1][streamID:4][len:4]，类型沿用 p2ptun（OPEN/DATA/CLOSE/KEEPALIVE
//     + KEEPALIVE_ACK/RESET）；web/sdk 的 mux.js 按同一格式组帧/拆帧；
//   - streamID 分配：发起方（dialer / 浏览器）用奇数 1,3,5…；接收方（listener / 节点）用偶数 2,4,6…
//     两边各自递增，永不撞号；
//   - 流 Close 是半关（只发 CLOSE，读方向继续到对端 CLOSE）；RESET 才是异常终止。
package net

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	stdnet "net"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// 帧类型（9 字节头：[type:1][streamID:4][len:4] + payload）。
const (
	frameOpen         = 1 // OPEN：开一条流（streamID 由发起方分配）
	frameData         = 2 // DATA：流上的字节
	frameClose        = 3 // CLOSE：发方不再写该流（半关）
	frameKeepalive    = 4 // KEEPALIVE：payload = 8 字节纳秒时间戳
	frameKeepaliveAck = 5 // KEEPALIVE_ACK：原样回显 payload
	frameReset        = 6 // RESET：异常终止该流

	classicMaxChunk            = 32 << 10
	classicMaxStreams          = 256
	classicStreamQueue         = 256
	classicKeepaliveInterval   = 15 * time.Second
	classicKeepaliveTimeout    = 45 * time.Second
	classicSendWait            = 60 * time.Second
	classicHighWater           = 4 << 20
	classicLowWater            = 1 << 20
	classicCtlQueue            = 256
	classicFrameHeaderSize     = 9
	classicIDStartInitiator    = 1
	classicIDStartNonInitiator = 2
)

var errStreamClosed = errors.New("net: write on closed stream")

// frameSink 是 classic 承载的字节管抽象：生产环境 = "ctl" DataChannel（*ctlChannel），
// 单测 = 内存 sink。sendFrame 负责组 9 字节帧，只有 DATA 帧走背压。
type frameSink interface {
	sendFrame(typ byte, id uint32, payload []byte) error
	recv() <-chan []byte
	done() <-chan struct{}
	close() error
}

// packFrame 组一帧：[type:1][streamID:4][len:4][payload]（大端）。
func packFrame(typ byte, id uint32, payload []byte) []byte {
	frame := make([]byte, classicFrameHeaderSize+len(payload))
	frame[0] = typ
	binary.BigEndian.PutUint32(frame[1:5], id)
	binary.BigEndian.PutUint32(frame[5:9], uint32(len(payload)))
	copy(frame[classicFrameHeaderSize:], payload)
	return frame
}

// parseFrame 拆一帧；长度不自洽返回 ok=false。
func parseFrame(frame []byte) (typ byte, id uint32, payload []byte, ok bool) {
	if len(frame) < classicFrameHeaderSize {
		return 0, 0, nil, false
	}
	typ = frame[0]
	id = binary.BigEndian.Uint32(frame[1:5])
	n := binary.BigEndian.Uint32(frame[5:9])
	if int(n) != len(frame)-classicFrameHeaderSize {
		return 0, 0, nil, false
	}
	return typ, id, frame[classicFrameHeaderSize:], true
}

// classicSession 是跑在一条有序字节管（ctl DataChannel）上的多路流 Session。
type classicSession struct {
	peerID    string
	meta      string
	sink      frameSink
	initiator bool

	regMu   sync.Mutex
	streams map[uint32]*classicStream
	nextID  uint32

	inbox     chan Stream
	done      chan struct{}
	once      sync.Once
	release   func()
	lastRecv  atomic.Int64
	peerAcked atomic.Bool
}

var _ Session = (*classicSession)(nil)
var _ Stream = (*classicStream)(nil)

// newClassicSession 在 sink 上建立 classic 会话；initiator = true 表示本端是拨号方（DataChannel 发起方）。
// release 在本会话结束（Close / 对端断开 / 字节管关闭）时调用一次，用来关掉底层资源（如 PeerConnection）。
func newClassicSession(peerID, meta string, sink frameSink, initiator bool, release func()) *classicSession {
	s := &classicSession{
		peerID:    peerID,
		meta:      meta,
		sink:      sink,
		initiator: initiator,
		streams:   make(map[uint32]*classicStream),
		nextID:    classicIDStartNonInitiator,
		inbox:     make(chan Stream, 64),
		done:      make(chan struct{}),
		release:   release,
	}
	if initiator {
		s.nextID = classicIDStartInitiator
	}
	s.lastRecv.Store(time.Now().UnixNano())
	go s.readLoop()
	go s.keepaliveLoop()
	return s
}

func (s *classicSession) PeerID() string        { return s.peerID }
func (s *classicSession) Proto() string         { return "classic" }
func (s *classicSession) OfferMeta() string     { return s.meta }
func (s *classicSession) Done() <-chan struct{} { return s.done }

func (s *classicSession) Close() error {
	s.finish()
	return nil
}

// finish 关闭会话：只执行一次（Close / 对端断开 / 字节管关闭 谁先到谁执行）。
func (s *classicSession) finish() {
	s.once.Do(func() {
		close(s.done)
		_ = s.sink.close()
		s.regMu.Lock()
		all := make([]*classicStream, 0, len(s.streams))
		for _, st := range s.streams {
			all = append(all, st)
		}
		s.streams = make(map[uint32]*classicStream)
		s.regMu.Unlock()
		for _, st := range all {
			st.abort(stdnet.ErrClosed)
		}
		if s.release != nil {
			s.release()
		}
	})
}

func (s *classicSession) lookup(id uint32) *classicStream {
	s.regMu.Lock()
	defer s.regMu.Unlock()
	return s.streams[id]
}

func (s *classicSession) remove(id uint32) *classicStream {
	s.regMu.Lock()
	st := s.streams[id]
	delete(s.streams, id)
	s.regMu.Unlock()
	return st
}

// OpenStream 发 OPEN 帧开一条新流（dialer 侧 / browser 侧）。
func (s *classicSession) OpenStream(ctx context.Context) (Stream, error) {
	select {
	case <-s.done:
		return nil, stdnet.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	s.regMu.Lock()
	if len(s.streams) >= classicMaxStreams {
		s.regMu.Unlock()
		return nil, errors.New("net: too many streams")
	}
	id := s.nextID
	s.nextID += 2
	if s.nextID < classicIDStartNonInitiator {
		s.nextID = 3 // uint32 回绕保护（实际打不到）
	}
	st := newClassicStream(s, id)
	s.streams[id] = st
	s.regMu.Unlock()
	if err := s.sink.sendFrame(frameOpen, id, nil); err != nil {
		s.remove(id)
		st.abort(err)
		return nil, err
	}
	return st, nil
}

// AcceptStream 取出对端 OPEN 的流（listener 侧）。
func (s *classicSession) AcceptStream() (Stream, error) {
	select {
	case st := <-s.inbox:
		return st, nil
	case <-s.done:
		return nil, stdnet.ErrClosed
	}
}

func (s *classicSession) readLoop() {
	for {
		select {
		case <-s.done:
			return
		case <-s.sink.done():
			s.finish()
			return
		case frame, ok := <-s.sink.recv():
			if !ok {
				s.finish()
				return
			}
			s.handleFrame(frame)
		}
	}
}

func (s *classicSession) handleFrame(frame []byte) {
	typ, id, payload, ok := parseFrame(frame)
	if !ok {
		return
	}
	s.lastRecv.Store(time.Now().UnixNano())
	switch typ {
	case frameKeepalive:
		s.peerAcked.Store(true)
		_ = s.sink.sendFrame(frameKeepaliveAck, id, payload)
	case frameKeepaliveAck:
		s.peerAcked.Store(true)
	case frameOpen:
		s.handleOpen(id)
	case frameData:
		if st := s.lookup(id); st != nil {
			st.push(payload)
		}
	case frameClose:
		if st := s.lookup(id); st != nil {
			st.remoteClose()
		}
	case frameReset:
		if st := s.remove(id); st != nil {
			st.abort(errors.New("net: stream reset by peer"))
		}
	}
}

func (s *classicSession) handleOpen(id uint32) {
	if s.lookup(id) != nil {
		return // 重复 OPEN：忽略
	}
	s.regMu.Lock()
	if len(s.streams) >= classicMaxStreams {
		s.regMu.Unlock()
		_ = s.sink.sendFrame(frameReset, id, nil)
		return
	}
	st := newClassicStream(s, id)
	s.streams[id] = st
	s.regMu.Unlock()
	select {
	case s.inbox <- st:
	case <-s.done:
		st.abort(stdnet.ErrClosed)
	}
}

// keepaliveLoop：classic 每 15s 发 KEEPALIVE；对端回过 ACK 后，45s 没收到任何帧就判定连接已断。
func (s *classicSession) keepaliveLoop() {
	t := time.NewTicker(classicKeepaliveInterval)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
			if s.peerAcked.Load() {
				last := time.Unix(0, s.lastRecv.Load())
				if time.Since(last) > classicKeepaliveTimeout {
					s.finish()
					return
				}
			}
			var ts [8]byte
			binary.BigEndian.PutUint64(ts[:], uint64(time.Now().UnixNano()))
			if err := s.sink.sendFrame(frameKeepalive, 0, ts[:]); err != nil {
				s.finish()
				return
			}
		}
	}
}

// classicStream 是 classic 会话上的一条有序双向流。
type classicStream struct {
	sess *classicSession
	id   uint32

	mu            sync.Mutex
	rem           []byte // 当前 chunk 里尚未读走的字节
	err           error  // 终止性错误（RESET / 会话关闭）
	remoteClosed  bool   // 收到对端 CLOSE；queue 排空后 Read 返回 io.EOF
	localClosed   bool   // 本端已 Close（发过 CLOSE）
	readDeadline  time.Time
	writeDeadline time.Time

	queue     chan []byte
	aborted   chan struct{}
	abortOnce sync.Once
}

func newClassicStream(sess *classicSession, id uint32) *classicStream {
	return &classicStream{
		sess:    sess,
		id:      id,
		queue:   make(chan []byte, classicStreamQueue),
		aborted: make(chan struct{}),
	}
}

// push 把 DATA 帧的 payload 排进流队列；会话关闭时返回 false。
func (st *classicStream) push(payload []byte) bool {
	if len(payload) == 0 {
		return true
	}
	cp := make([]byte, len(payload))
	copy(cp, payload)
	select {
	case <-st.aborted:
		return false
	case <-st.sess.done:
		return false
	default:
	}
	select {
	case st.queue <- cp:
		return true
	case <-st.aborted:
		return false
	case <-st.sess.done:
		return false
	}
}

func (st *classicStream) abort(err error) {
	st.mu.Lock()
	if st.err == nil {
		st.err = err
	}
	st.mu.Unlock()
	st.abortOnce.Do(func() { close(st.aborted) })
}

// remoteClose 处理对端 CLOSE（半关）：本端仍可继续写，直到自己也 Close。
func (st *classicStream) remoteClose() {
	st.mu.Lock()
	st.remoteClosed = true
	both := st.localClosed
	st.mu.Unlock()
	if both {
		st.sess.remove(st.id)
	}
}

func (st *classicStream) Read(p []byte) (int, error) {
	for {
		st.mu.Lock()
		if len(st.rem) > 0 {
			n := copy(p, st.rem)
			st.rem = st.rem[n:]
			st.mu.Unlock()
			return n, nil
		}
		if st.err != nil {
			err := st.err
			st.mu.Unlock()
			return 0, err
		}
		remoteClosed := st.remoteClosed
		dl := st.readDeadline
		st.mu.Unlock()

		if remoteClosed {
			// 先排空队列里已到的 DATA，再报 EOF。
			select {
			case chunk := <-st.queue:
				st.mu.Lock()
				st.rem = chunk
				st.mu.Unlock()
				continue
			default:
				return 0, io.EOF
			}
		}

		timer, timerC := deadlineTimer(dl)
		select {
		case chunk := <-st.queue:
			stopTimer(timer)
			st.mu.Lock()
			st.rem = chunk
			st.mu.Unlock()
		case <-st.aborted:
			stopTimer(timer)
			st.mu.Lock()
			err := st.err
			st.mu.Unlock()
			if err != nil {
				return 0, err
			}
			return 0, stdnet.ErrClosed
		case <-st.sess.done:
			stopTimer(timer)
			return 0, stdnet.ErrClosed
		case <-timerC:
			return 0, os.ErrDeadlineExceeded
		}
	}
}

func (st *classicStream) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		st.mu.Lock()
		if st.err != nil {
			err := st.err
			st.mu.Unlock()
			return total, err
		}
		if st.localClosed {
			st.mu.Unlock()
			return total, errStreamClosed
		}
		dl := st.writeDeadline
		st.mu.Unlock()
		if !dl.IsZero() && time.Now().After(dl) {
			return total, os.ErrDeadlineExceeded
		}
		n := len(p)
		if n > classicMaxChunk {
			n = classicMaxChunk
		}
		if err := st.sess.sink.sendFrame(frameData, st.id, p[:n]); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

// Close 是半关：发 CLOSE 帧，本端不再写；读方向继续到对端 CLOSE / 会话结束。
func (st *classicStream) Close() error {
	st.mu.Lock()
	if st.localClosed {
		st.mu.Unlock()
		return nil
	}
	st.localClosed = true
	both := st.remoteClosed
	st.mu.Unlock()
	if both {
		st.sess.remove(st.id)
	}
	return st.sess.sink.sendFrame(frameClose, st.id, nil)
}

func (st *classicStream) SetDeadline(t time.Time) error {
	st.mu.Lock()
	st.readDeadline = t
	st.writeDeadline = t
	st.mu.Unlock()
	return nil
}

func (st *classicStream) SetReadDeadline(t time.Time) error {
	st.mu.Lock()
	st.readDeadline = t
	st.mu.Unlock()
	return nil
}

func (st *classicStream) SetWriteDeadline(t time.Time) error {
	st.mu.Lock()
	st.writeDeadline = t
	st.mu.Unlock()
	return nil
}

// deadlineTimer 为 zero deadline 返回 (nil, nil)；否则返回定时器与它的通道。
func deadlineTimer(dl time.Time) (*time.Timer, <-chan time.Time) {
	if dl.IsZero() {
		return nil, nil
	}
	d := time.Until(dl)
	if d < 0 {
		d = 0
	}
	t := time.NewTimer(d)
	return t, t.C
}

func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}
