// rtc.test.mjs — 浏览器 offerer 流程（伪 RTCPeerConnection + 伪 signaling，不需要真浏览器）。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { establish, ctlHandshake, CTL_LABEL, CTL_INIT, OFFER_METADATA, DEFAULT_ICE_SERVERS, randomId } from './rtc.js'

const NODE = '0123456789abcdef0123456789abcdef'
const tick = () => new Promise((r) => setTimeout(r, 0))

class FakeSignaling {
  constructor() {
    this.sent = []
    this.onSignal = null
  }
  send(type, dst, payload) {
    this.sent.push({ type, dst, payload })
    return true
  }
  emit(type, src, sig) {
    if (this.onSignal) this.onSignal(type, src, sig)
  }
}

class FakeDC {
  constructor(label, options) {
    this.label = label
    this.options = options
    this.readyState = 'connecting'
    this.binaryType = 'blob'
    this.sent = []
    this.onopen = null
    this.onmessage = null
    this.onclose = null
    this.closed = false
  }
  send(d) {
    this.sent.push(d)
  }
  close() {
    this.closed = true
    this.readyState = 'closed'
  }
  open() {
    this.readyState = 'open'
    if (this.onopen) this.onopen({})
  }
}

class FakePC {
  static last = null
  constructor(config) {
    this.config = config
    this.connectionState = 'new'
    this.localDescription = null
    this.remoteDescription = null
    this.candidates = []
    this.closed = false
    this.dc = null
    this.onicecandidate = null
    this.onconnectionstatechange = null
    FakePC.last = this
  }
  createDataChannel(label, options) {
    this.dc = new FakeDC(label, options)
    return this.dc
  }
  async createOffer() {
    return { type: 'offer', sdp: 'v=0\r\nfake-offer-sdp' }
  }
  async setLocalDescription(d) {
    this.localDescription = { type: d.type, sdp: d.sdp }
  }
  async setRemoteDescription(d) {
    this.remoteDescription = d
  }
  async addIceCandidate(c) {
    this.candidates.push(c)
  }
  close() {
    this.closed = true
    this.connectionState = 'closed'
  }
}

describe('rtc/establish（browser = offerer）', () => {
  it('createDataChannel("ctl",{ordered:true}) → OFFER(metadata p2pd/1;proto=classic) → 缓存候选 → ANSWER → 候选灌入 → DC open resolve', async () => {
    const sig = new FakeSignaling()
    const p = establish({ signaling: sig, nodeId: NODE, RTCPeerConnectionImpl: FakePC, timeoutMs: 500, connectionId: 'c1' })
    await tick()
    assert.equal(sig.sent.length, 1)
    const offer = sig.sent[0]
    assert.equal(offer.type, 'OFFER')
    assert.equal(offer.dst, NODE)
    assert.equal(offer.payload.type, 'data')
    assert.equal(offer.payload.connectionId, 'c1')
    assert.equal(offer.payload.label, 'ctl')
    assert.equal(offer.payload.metadata, 'p2pd/1;proto=classic')
    assert.equal(OFFER_METADATA, 'p2pd/1;proto=classic')
    assert.equal(offer.payload.reliable, true)
    assert.equal(offer.payload.serialization, 'binary')
    assert.deepEqual(offer.payload.sdp, { type: 'offer', sdp: 'v=0\r\nfake-offer-sdp' })

    const pc = FakePC.last
    assert.ok(Array.isArray(pc.config.iceServers) && pc.config.iceServers.length === DEFAULT_ICE_SERVERS.length)
    assert.equal(pc.dc.label, 'ctl')
    assert.deepEqual(pc.dc.options, { ordered: true })
    assert.equal(pc.dc.binaryType, 'arraybuffer')

    // remote description 之前的 CANDIDATE 先缓存
    sig.emit('CANDIDATE', NODE, { type: 'data', connectionId: 'c1', candidate: { candidate: 'candidate:1 1 udp 1 10.0.0.1 5000 typ host', sdpMid: '0', sdpMLineIndex: 0 } })
    assert.equal(pc.candidates.length, 0)

    // 来自别的 nodeID / 别的 connectionId 的信令被丢弃（pin nodeID）
    sig.emit('ANSWER', 'ffffffffffffffffffffffffffffffff', { type: 'data', connectionId: 'c1', sdp: { type: 'answer', sdp: 'evil' } })
    sig.emit('ANSWER', NODE, { type: 'data', connectionId: 'other-conn', sdp: { type: 'answer', sdp: 'evil' } })
    await tick()
    assert.equal(pc.remoteDescription, null)

    // 正确 ANSWER → setRemoteDescription → flush 缓存候选
    sig.emit('ANSWER', NODE, { type: 'data', connectionId: 'c1', sdp: { type: 'answer', sdp: 'v=0\r\nfake-answer-sdp' } })
    await tick()
    await tick()
    assert.deepEqual(pc.remoteDescription, { type: 'answer', sdp: 'v=0\r\nfake-answer-sdp' })
    assert.equal(pc.candidates.length, 1)
    assert.equal(pc.candidates[0].candidate, 'candidate:1 1 udp 1 10.0.0.1 5000 typ host')

    // 之后的 CANDIDATE 直接 addIceCandidate
    sig.emit('CANDIDATE', NODE, { type: 'data', connectionId: 'c1', candidate: { candidate: 'candidate:2', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: 'uf' } })
    await tick()
    assert.equal(pc.candidates.length, 2)
    assert.equal(pc.candidates[1].usernameFragment, 'uf')

    // 本地 ICE 候选 → CANDIDATE 信令
    pc.onicecandidate({ candidate: { toJSON: () => ({ candidate: 'candidate:9 1 udp 1 192.168.1.2 6000 typ host', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: 'uf2' }) } })
    const last = sig.sent[sig.sent.length - 1]
    assert.equal(last.type, 'CANDIDATE')
    assert.equal(last.dst, NODE)
    assert.deepEqual(last.payload, {
      type: 'data',
      connectionId: 'c1',
      candidate: { candidate: 'candidate:9 1 udp 1 192.168.1.2 6000 typ host', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: 'uf2' },
    })
    // null candidate（gathering 结束）不发
    const before = sig.sent.length
    pc.onicecandidate({ candidate: null })
    assert.equal(sig.sent.length, before)

    // DC open → resolve
    pc.dc.open()
    const conn = await p
    assert.equal(conn.connectionId, 'c1')
    assert.equal(conn.label, 'ctl')
    assert.equal(conn.pc, pc)
    assert.equal(conn.dc, pc.dc)
    conn.close()
    assert.equal(pc.dc.closed, true)
    assert.equal(pc.closed, true)
  })

  it('收到 LEAVE → ERR_CONNECT', async () => {
    const sig = new FakeSignaling()
    const p = establish({ signaling: sig, nodeId: NODE, RTCPeerConnectionImpl: FakePC, timeoutMs: 500 })
    await tick()
    sig.emit('LEAVE', NODE, {})
    await assert.rejects(p, (e) => e.code === 'ERR_CONNECT')
    assert.equal(FakePC.last.closed, true)
  })

  it('connectionState=failed → ERR_CONNECT', async () => {
    const sig = new FakeSignaling()
    const p = establish({ signaling: sig, nodeId: NODE, RTCPeerConnectionImpl: FakePC, timeoutMs: 500 })
    await tick()
    const pc = FakePC.last
    pc.connectionState = 'failed'
    pc.onconnectionstatechange()
    await assert.rejects(p, (e) => e.code === 'ERR_CONNECT')
  })

  it('超时（只来 ANSWER 但 DC 不 open）→ ERR_CONNECT', async () => {
    const sig = new FakeSignaling()
    const p = establish({ signaling: sig, nodeId: NODE, RTCPeerConnectionImpl: FakePC, timeoutMs: 25 })
    await tick()
    const ref = sig.sent[0].payload.connectionId
    sig.emit('ANSWER', NODE, { type: 'data', connectionId: ref, sdp: { type: 'answer', sdp: 'x' } })
    await assert.rejects(p, (e) => e.code === 'ERR_CONNECT')
    assert.equal(FakePC.last.closed, true)
  })

  it('没有 RTCPeerConnection → ERR_NO_RTC；没有 signaling → ERR_CONNECT', async () => {
    // Node 里没有全局 RTCPeerConnection
    await assert.rejects(() => establish({ signaling: new FakeSignaling(), nodeId: NODE }), (e) => e.code === 'ERR_NO_RTC')
    await assert.rejects(() => establish({ nodeId: NODE, RTCPeerConnectionImpl: FakePC }), (e) => e.code === 'ERR_CONNECT')
  })

  it('randomId：16 位小写 hex', () => {
    const id = randomId(8)
    assert.match(id, /^[0-9a-f]{16}$/)
    assert.notEqual(randomId(8), id)
  })
})

describe('rtc/ctlHandshake（与 Go net/link.go handshakeListener 对齐）', () => {
  it('先发 init JSON，收到节点 init 后 resolve 并释放 onmessage', async () => {
    const dc = new FakeDC(CTL_LABEL, { ordered: true })
    dc.readyState = 'open'
    const p = ctlHandshake(dc, { timeoutMs: 200 })
    assert.equal(dc.sent.length, 1)
    const sent = JSON.parse(new TextDecoder().decode(dc.sent[0]))
    assert.deepEqual(sent, { type: 'init', proto: 'classic' })
    assert.deepEqual({ ...CTL_INIT }, { type: 'init', proto: 'classic' })
    const reply = new TextEncoder().encode('{"type":"init","proto":"classic"}').buffer
    dc.onmessage({ data: reply })
    await p
    assert.equal(dc.onmessage, null)
    assert.equal(dc.onclose, null)
  })

  it('节点回 error → ERR_CONNECT；回错 proto → ERR_PROTOCOL', async () => {
    const mk = () => {
      const dc = new FakeDC(CTL_LABEL, { ordered: true })
      dc.readyState = 'open'
      return dc
    }
    const dc1 = mk()
    const p1 = ctlHandshake(dc1, { timeoutMs: 200 })
    dc1.onmessage({ data: new TextEncoder().encode('{"type":"error","error":"proto mismatch"}').buffer })
    await assert.rejects(p1, (e) => e.code === 'ERR_CONNECT')

    const dc2 = mk()
    const p2 = ctlHandshake(dc2, { timeoutMs: 200 })
    dc2.onmessage({ data: new TextEncoder().encode('{"type":"init","proto":"quic"}').buffer })
    await assert.rejects(p2, (e) => e.code === 'ERR_PROTOCOL')
  })

  it('节点不回 init → ERR_TIMEOUT；握手期间 DC 关闭 → ERR_CONNECT', async () => {
    const dc = new FakeDC(CTL_LABEL, { ordered: true })
    dc.readyState = 'open'
    await assert.rejects(() => ctlHandshake(dc, { timeoutMs: 20 }), (e) => e.code === 'ERR_TIMEOUT')

    const dc2 = new FakeDC(CTL_LABEL, { ordered: true })
    dc2.readyState = 'open'
    const p = ctlHandshake(dc2, { timeoutMs: 200 })
    dc2.onclose({})
    await assert.rejects(p, (e) => e.code === 'ERR_CONNECT')
  })
})