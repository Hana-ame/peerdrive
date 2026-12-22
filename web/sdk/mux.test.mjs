// mux.test.mjs — 9 字节帧多路复用：字节级对拍 Go 侧格式 + 流语义。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { FRAME, FRAME_HEADER_SIZE, MAX_CHUNK, encodeFrame, FrameDecoder, Mux } from './mux.js'

const tick = () => new Promise((r) => setTimeout(r, 0))
const concat = (...arrs) => {
  let total = 0
  for (const a of arrs) total += a.length
  const out = new Uint8Array(total)
  let off = 0
  for (const a of arrs) {
    out.set(a, off)
    off += a.length
  }
  return out
}

// 两端直接互投字节的 Mux 对（没有 DataChannel，只有 send/frame 语义）。
function pair() {
  const sent = []
  let a = null
  let b = null
  const acceptedA = []
  const acceptedB = []
  a = new Mux({
    send: (frame) => {
      sent.push({ from: 'a', frame: new Uint8Array(frame) })
      b.handleData(frame)
    },
    onStream: (st) => acceptedA.push(st),
  })
  b = new Mux({
    send: (frame) => {
      sent.push({ from: 'b', frame: new Uint8Array(frame) })
      a.handleData(frame)
    },
    onStream: (st) => acceptedB.push(st),
  })
  return { a, b, sent, acceptedA, acceptedB }
}

describe('mux/帧字节布局（对拍 Go 侧 [type:1][id:4 BE][len:4 BE]）', () => {
  it('encodeFrame: DATA id=0x01020304 payload="abc"', () => {
    const f = encodeFrame(FRAME.DATA, 0x01020304, Uint8Array.from([0x61, 0x62, 0x63]))
    assert.deepEqual(Array.from(f), [2, 1, 2, 3, 4, 0, 0, 0, 3, 0x61, 0x62, 0x63])
    assert.equal(FRAME_HEADER_SIZE, 9)
  })

  it('空 payload 只有 9 字节头（OPEN/FIN/PING 都用它）', () => {
    assert.deepEqual(Array.from(encodeFrame(FRAME.OPEN, 1, null)), [1, 0, 0, 0, 1, 0, 0, 0, 0])
    assert.deepEqual(Array.from(encodeFrame(FRAME.CLOSE, 1)), [3, 0, 0, 0, 1, 0, 0, 0, 0])
    assert.deepEqual(Array.from(encodeFrame(FRAME.PING, 0xffffffff)), [4, 255, 255, 255, 255, 0, 0, 0, 0])
  })

  it('decode 手写 Go 夹具：frameData(id=7,"abc") + frameFin(id=7) 连在一起', () => {
    const fixture = new Uint8Array([
      0x02, 0x00, 0x00, 0x00, 0x07, 0x00, 0x00, 0x00, 0x03, 0x61, 0x62, 0x63,
      0x03, 0x00, 0x00, 0x00, 0x07, 0x00, 0x00, 0x00, 0x00,
    ])
    const frames = new FrameDecoder().push(fixture)
    assert.equal(frames.length, 2)
    assert.equal(frames[0].type, FRAME.DATA)
    assert.equal(frames[0].id, 7)
    assert.deepEqual(Array.from(frames[0].payload), [0x61, 0x62, 0x63])
    assert.equal(frames[1].type, FRAME.CLOSE)
    assert.equal(frames[1].id, 7)
    assert.equal(frames[1].payload.length, 0)
  })

  it('帧类型数值与 p2ptun bridge.go 一致（OPEN=1 DATA=2 CLOSE=3 PING=4 PONG=5 RST=6）', () => {
    assert.deepEqual({ ...FRAME }, { OPEN: 1, DATA: 2, CLOSE: 3, PING: 4, PONG: 5, RST: 6 })
  })

  it('一帧被拆成 1 字节切片 / 多帧粘包都能还原', () => {
    const a = encodeFrame(FRAME.DATA, 1, Uint8Array.from([1, 2, 3, 4, 5]))
    const b = encodeFrame(FRAME.PING, 0, Uint8Array.from([9, 9, 9, 9, 9, 9, 9, 9]))
    const all = concat(a, b)
    const dec = new FrameDecoder()
    const got = []
    for (let i = 0; i < all.length; i++) got.push(...dec.push(all.subarray(i, i + 1)))
    assert.equal(got.length, 2)
    assert.equal(got[0].type, FRAME.DATA)
    assert.equal(got[0].id, 1)
    assert.deepEqual(Array.from(got[0].payload), [1, 2, 3, 4, 5])
    assert.equal(got[1].type, FRAME.PING)
    assert.equal(got[1].payload.length, 8)
    assert.equal(dec.pending, 0)
    // 粘包：两条帧一次喂入
    const both = new FrameDecoder().push(all)
    assert.equal(both.length, 2)
    assert.equal(both[1].type, FRAME.PING)
  })

  it('超长 len 声明 → ERR_PROTOCOL（不分配内存）', () => {
    const bogus = Uint8Array.from([2, 0, 0, 0, 1, 0xff, 0, 0, 0])
    assert.throws(() => new FrameDecoder().push(bogus), (e) => e.code === 'ERR_PROTOCOL')
  })
})

describe('mux/流语义', () => {
  it('openStream：OPEN 帧 id 从 1 递增；对端 onStream 收到同 id 的流', async () => {
    const { a, b, sent, acceptedB } = pair()
    const s1 = a.openStream()
    const s2 = a.openStream()
    assert.equal(s1.id, 1)
    assert.equal(s2.id, 2)
    await tick()
    assert.equal(acceptedB.length, 2)
    assert.equal(acceptedB[0].id, 1)
    assert.equal(acceptedB[1].id, 2)
    const openFrames = sent.filter((x) => x.frame[0] === FRAME.OPEN)
    assert.equal(openFrames.length, 2)
    assert.deepEqual(Array.from(openFrames[0].frame), [1, 0, 0, 0, 1, 0, 0, 0, 0])
    assert.deepEqual(Array.from(openFrames[1].frame), [1, 0, 0, 0, 2, 0, 0, 0, 0])
  })

  it('DATA 双向 + CLOSE(FIN) → read() 依次返回块，然后 null；多流互不串线', async () => {
    const { a, acceptedB } = pair()
    const s1 = a.openStream()
    const s2 = a.openStream()
    const enc = new TextEncoder()
    await Promise.all([s1.write(enc.encode('stream-one')), s2.write(enc.encode('stream-two'))])
    await tick()
    const b1 = acceptedB.find((x) => x.id === s1.id)
    const b2 = acceptedB.find((x) => x.id === s2.id)
    assert.equal(new TextDecoder().decode(await b1.read()), 'stream-one')
    assert.equal(new TextDecoder().decode(await b2.read()), 'stream-two')
    await s1.end()
    assert.equal(await b1.read(), null)
    // 回程：B 侧往同一条流写响应
    await b1.write(enc.encode('reply'))
    await b1.end()
    assert.equal(new TextDecoder().decode(await s1.read()), 'reply')
    assert.equal(await s1.read(), null)
  })

  it('write 按 MAX_CHUNK(32KiB) 切 DATA 帧', async () => {
    const { a, sent, acceptedB } = pair()
    const st = a.openStream()
    const big = new Uint8Array(MAX_CHUNK * 2 + 5)
    big.fill(7)
    await st.write(big)
    await tick()
    const dataFrames = sent.filter((x) => x.from === 'a' && x.frame[0] === FRAME.DATA)
    assert.equal(dataFrames.length, 3)
    assert.equal(dataFrames[0].frame.length, 9 + MAX_CHUNK)
    assert.equal(dataFrames[1].frame.length, 9 + MAX_CHUNK)
    assert.equal(dataFrames[2].frame.length, 9 + 5)
    const bst = acceptedB[0]
    const parts = []
    for (;;) {
      const c = await bst.read()
      if (c === null) break
      parts.push(c)
      if (parts.length === 3) await st.end()
    }
    assert.deepEqual(concat(...parts), big)
  })

  it('PING → 自动回 PONG（同 id、同 payload）；对端 onPong 收到', async () => {
    const { a, b, sent } = pair()
    const got = []
    b.onPong = (payload) => got.push(Array.from(payload))
    await b._sendFrame(FRAME.PING, 0, Uint8Array.from([1, 2, 3, 4, 5, 6, 7, 8]))
    await tick()
    await tick()
    assert.deepEqual(got, [[1, 2, 3, 4, 5, 6, 7, 8]])
    const pong = sent.find((x) => x.from === 'a' && x.frame[0] === FRAME.PONG)
    assert.ok(pong, 'client must answer PING with PONG')
    assert.deepEqual(Array.from(pong.frame), [5, 0, 0, 0, 0, 0, 0, 0, 8, 1, 2, 3, 4, 5, 6, 7, 8])
  })

  it('RST → 对端 read() 以 ERR_RESET reject', async () => {
    const { a, acceptedB } = pair()
    const st = a.openStream()
    await tick()
    const bst = acceptedB[0]
    const pending = bst.read()
    await st.reset()
    await assert.rejects(pending, (e) => e.code === 'ERR_RESET')
  })

  it('mux.close() → 挂起的 read() 以 ERR_CLOSED reject；之后 openStream/write 拒绝', async () => {
    const { a } = pair()
    const st = a.openStream()
    const pending = st.read()
    a.close()
    await assert.rejects(pending, (e) => e.code === 'ERR_CLOSED')
    assert.throws(() => a.openStream(), (e) => e.code === 'ERR_CLOSED')
    await assert.rejects(() => st.write(new Uint8Array([1])), (e) => e.code === 'ERR_CLOSED')
  })

  it('未知帧类型被忽略（向前兼容）', async () => {
    const { a, sent } = pair()
    a.handleData(encodeFrame(99, 5, Uint8Array.from([1, 2])))
    await tick()
    assert.equal(sent.length, 0)
  })
})