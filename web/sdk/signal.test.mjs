// signal.test.mjs — PeerJS 兼容信令 WS 子集（伪 WebSocket 驱动）。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { buildSignalUrl, Signaling } from './signal.js'

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

class FakeWS {
  static instances = []
  constructor(url) {
    this.url = url
    this.readyState = 0
    this.sent = []
    this.onmessage = null
    this.onclose = null
    this.onerror = null
    this.closed = false
    FakeWS.instances.push(this)
  }
  send(data) {
    this.sent.push(JSON.parse(data))
  }
  close() {
    this.closed = true
    this.readyState = 3
    if (this.onclose) this.onclose({})
  }
  // ---- test drivers ----
  serverOpen() {
    this.readyState = 1
    this.onmessage({ data: JSON.stringify({ type: 'OPEN' }) })
  }
  serverSend(obj) {
    this.onmessage({ data: typeof obj === 'string' ? obj : JSON.stringify(obj) })
  }
  serverClose() {
    this.readyState = 3
    if (this.onclose) this.onclose({})
  }
}

function lastWS() {
  return FakeWS.instances[FakeWS.instances.length - 1]
}

describe('signal/buildSignalUrl（对齐 net/peerjs.go buildPeerJSURL）', () => {
  it('https→wss、补 /peerjs、带 key/id/token/version', () => {
    assert.equal(
      buildSignalUrl('https://signal.example.com', { id: 'web-1', token: 'tok' }),
      'wss://signal.example.com/peerjs?key=peerjs&id=web-1&token=tok&version=1.5.2',
    )
  })
  it('http→ws；裸 host→wss://；已带 /peerjs 不重复；尾斜杠去掉；id/token URL 编码', () => {
    assert.equal(buildSignalUrl('http://h:9000/', { id: 'a', token: 'b' }), 'ws://h:9000/peerjs?key=peerjs&id=a&token=b&version=1.5.2')
    assert.equal(buildSignalUrl('signal.example.com', { id: 'a', token: 'b' }).startsWith('wss://signal.example.com/peerjs?'), true)
    assert.equal(buildSignalUrl('wss://h/peerjs', { id: 'a', token: 'b' }).startsWith('wss://h/peerjs?'), true)
    assert.equal(buildSignalUrl('wss://h/peerjs/', { id: 'a', token: 'b' }).startsWith('wss://h/peerjs?'), true)
    assert.ok(buildSignalUrl('wss://h', { id: 'a b', token: 'x/y' }).includes('id=a%20b'))
    assert.ok(buildSignalUrl('wss://h', { id: 'a', token: 'x/y' }).includes('token=x%2Fy'))
  })
  it('空地址 → ERR_NO_SIGNAL；未知 scheme → ERR_INVITE', () => {
    assert.throws(() => buildSignalUrl(''), (e) => e.code === 'ERR_NO_SIGNAL')
    assert.throws(() => buildSignalUrl('ftp://h'), (e) => e.code === 'ERR_INVITE')
  })
})

describe('signal/Signaling 生命周期', () => {
  it('等 OPEN 才 resolve；之后可 send；HEARTBEAT 周期发送', async () => {
    const sig = new Signaling('wss://h/peerjs?key=peerjs&id=1', { WebSocketImpl: FakeWS, heartbeatMs: 10 })
    let resolved = false
    const p = sig.connect().then(() => {
      resolved = true
    })
    const ws = lastWS()
    assert.equal(ws.url, 'wss://h/peerjs?key=peerjs&id=1')
    await sleep(5)
    assert.equal(resolved, false)
    ws.serverOpen()
    await p
    assert.equal(resolved, true)
    assert.equal(sig.send('OFFER', 'node-1', { a: 1 }), true)
    assert.deepEqual(ws.sent[0], { type: 'OFFER', dst: 'node-1', payload: { a: 1 } })
    await sleep(35)
    assert.ok(ws.sent.some((m) => m.type === 'HEARTBEAT'), 'heartbeat sent')
    sig.close()
    assert.equal(sig.closed, true)
    assert.equal(ws.closed, true)
    assert.equal(sig.send('OFFER', 'node-1', {}), false)
  })

  it('OPEN 前收到 ERROR / ID-TAKEN → ERR_SIGNAL', async () => {
    for (const type of ['ERROR', 'ID-TAKEN']) {
      const sig = new Signaling('wss://h/peerjs', { WebSocketImpl: FakeWS })
      const p = sig.connect()
      const ws = lastWS()
      ws.serverSend({ type, payload: { type, msg: 'taken' } })
      await assert.rejects(p, (e) => e.code === 'ERR_SIGNAL')
      assert.equal(ws.closed, true)
    }
  })

  it('OPEN 超时 → ERR_TIMEOUT 且关闭 ws', async () => {
    const sig = new Signaling('wss://h/peerjs', { WebSocketImpl: FakeWS, openTimeoutMs: 15 })
    const p = sig.connect()
    const ws = lastWS()
    await assert.rejects(p, (e) => e.code === 'ERR_TIMEOUT')
    assert.equal(ws.closed, true)
  })

  it('OPEN 前 ws 关闭 → ERR_CONNECT；ws error → ERR_CONNECT', async () => {
    const s1 = new Signaling('wss://h/peerjs', { WebSocketImpl: FakeWS })
    const p1 = s1.connect()
    lastWS().serverClose()
    await assert.rejects(p1, (e) => e.code === 'ERR_CONNECT')

    const s2 = new Signaling('wss://h/peerjs', { WebSocketImpl: FakeWS })
    const p2 = s2.connect()
    lastWS().onerror({})
    await assert.rejects(p2, (e) => e.code === 'ERR_CONNECT')
  })

  it('OFFER/ANSWER/CANDIDATE/LEAVE 转发给 onSignal(type, src, payload)；非 JSON 忽略', async () => {
    const sig = new Signaling('wss://h/peerjs', { WebSocketImpl: FakeWS })
    const p = sig.connect()
    const ws = lastWS()
    ws.serverOpen()
    await p
    const got = []
    sig.onSignal = (type, src, payload) => got.push({ type, src, payload })
    ws.serverSend('not-json{{{')
    ws.serverSend({ type: 'HEARTBEAT' })
    ws.serverSend({ type: 'ANSWER', src: 'node-1', payload: { sdp: { type: 'answer', sdp: 'x' }, connectionId: 'c1' } })
    ws.serverSend({ type: 'CANDIDATE', src: 'node-1', payload: { candidate: { candidate: 'c' } } })
    ws.serverSend({ type: 'LEAVE', src: 'node-1', payload: { connectionId: 'c1' } })
    ws.serverSend({ type: 'OFFER', src: 'node-2', payload: { metadata: 'p2pd/1;proto=classic' } })
    assert.deepEqual(got.map((g) => g.type), ['ANSWER', 'CANDIDATE', 'LEAVE', 'OFFER'])
    assert.equal(got[0].src, 'node-1')
    assert.equal(got[0].payload.sdp.sdp, 'x')
    assert.equal(got[3].payload.metadata, 'p2pd/1;proto=classic')
    sig.close()
  })

  it('OPEN 后服务端关闭 → onClose 回调', async () => {
    const sig = new Signaling('wss://h/peerjs', { WebSocketImpl: FakeWS })
    const p = sig.connect()
    const ws = lastWS()
    ws.serverOpen()
    await p
    let called = 0
    sig.onClose = () => called++
    ws.serverClose()
    assert.equal(called, 1)
    assert.equal(sig.closed, true)
  })

  it('WebSocket 实现不是函数 → ERR_NO_WS', () => {
    assert.throws(() => new Signaling('wss://h/peerjs', { WebSocketImpl: 123 }), (e) => e.code === 'ERR_NO_WS')
  })
})