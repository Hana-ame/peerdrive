// client.test.mjs — 端到端：connect → hello → share → open → save（伪 WS + 伪 PC + 伪服务端按 wire.md 应答，响应故意分片/粘包）。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { connect, findEntry } from './index.js'
import { FRAME, FrameDecoder, encodeFrame, EMPTY_BYTES, concatBytes } from './mux.js'
import { encodeMsg } from './rpc.js'

const NODE = '0123456789abcdef0123456789abcdef'
const TOKEN = 'v1.tok.sig'
const CONTENT = new TextEncoder().encode('hello peerdrive! ' + 'x'.repeat(100))
const SHA = createHash('sha256').update(CONTENT).digest('hex')
const CHUNK_SIZE = 32
const CHUNKS = []
for (let off = 0, i = 0; off < CONTENT.length; off += CHUNK_SIZE, i += 1) {
  const part = CONTENT.subarray(off, Math.min(CONTENT.length, off + CHUNK_SIZE))
  CHUNKS.push({ i, off, n: part.length, sha: createHash('sha256').update(part).digest('hex') })
}
const URI = `p2pdrive://${NODE}?s=${encodeURIComponent('wss://signal.example.com')}&t=${encodeURIComponent(TOKEN)}`
const tick = () => new Promise((r) => setTimeout(r, 0))
// mux.concatBytes 只接受两个参数（热路径无分配），这里给测试用一个折叠版的多块拼接。
const cat = (...arrs) => arrs.reduce((acc, cur) => concatBytes(acc, cur), EMPTY_BYTES)

function makeFileEnv() {
  const files = []
  const env = {
    showSaveFilePicker: async ({ suggestedName }) => ({
      createWritable: async () => {
        const f = { name: suggestedName, chunks: [], closed: false, aborted: false }
        files.push(f)
        return {
          write: async (c) => {
            f.chunks.push(new Uint8Array(c))
          },
          close: async () => {
            f.closed = true
          },
          abort: async () => {
            f.aborted = true
          },
        }
      },
    }),
    document: null,
    URL: null,
    Blob: null,
    setTimeout: null,
  }
  return { env, files }
}

function makeMemoryResumeStore() {
  const tasks = new Map()
  const parts = new Map()
  return {
    tasks,
    parts,
    async available() { return true },
    async getTask(id) {
      const t = tasks.get(id)
      return t ? { ...t } : null
    },
    async putTask(task) { tasks.set(task.id, { ...task }) },
    async deleteTask(id) { tasks.delete(id) },
    async listTasks(inviteKey) {
      return Array.from(tasks.values())
        .filter((t) => !inviteKey || t.inviteKey === inviteKey)
        .map((t) => ({ ...t }))
        .sort((a, b) => (b.updatedAt || 0) - (a.updatedAt || 0))
    },
    async partSize(name) {
      const p = parts.get(name)
      return p ? p.length : -1
    },
    async openPart(name, done, opts = {}) {
      const want = Number(done) || 0
      let p = parts.get(name) || new Uint8Array(0)
      if (opts.reset) {
        parts.set(name, new Uint8Array(0))
        return
      }
      if (p.length < want) throw new Error('part missing')
      if (p.length > want) {
        p = p.slice(0, want)
        parts.set(name, p)
      } else if (!parts.has(name)) {
        parts.set(name, p)
      }
    },
    async writePart(name, at, bytes) {
      const old = parts.get(name) || new Uint8Array(0)
      const end = at + bytes.length
      let next = old
      if (end > old.length) {
        next = new Uint8Array(end)
        next.set(old)
      }
      next.set(bytes, at)
      parts.set(name, next)
    },
    async closePart() {},
    async removePart(name) { parts.delete(name) },
    async getFile(name) {
      const p = parts.get(name)
      if (!p) throw new Error('NotFoundError')
      const data = p.slice()
      return {
        size: data.length,
        slice: (a, b) => ({
          async arrayBuffer() {
            const out = data.slice(a, b)
            return out.buffer.slice(out.byteOffset, out.byteOffset + out.byteLength)
          },
        }),
      }
    },
    async sha256Part(name) {
      const p = parts.get(name)
      if (!p) throw new Error('NotFoundError')
      return createHash('sha256').update(p).digest('hex')
    },
    close() {},
  }
}

function makeHarness(opts = {}) {
  const log = { wsUrls: [], offers: [], heartbeat: 0 }
  const requests = []
  const pcs = []
  const dcs = []
  const streams = new Map()
  let ws = null
  let decoder = null

  const deliver = (dc, bytes) => {
    const ab = bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength)
    dc.onmessage({ data: ab })
  }

  // 把响应拆成 13 字节的 DATA 帧 + CLOSE 帧，且每两个帧粘进同一条 DataChannel 消息里。
  const respond = (dc, id, parts) => {
    const all = Array.isArray(parts) ? cat(...parts) : parts
    const frames = []
    let off = 0
    while (off < all.length) {
      const n = Math.min(13, all.length - off)
      frames.push(encodeFrame(FRAME.DATA, id, all.subarray(off, off + n)))
      off += n
    }
    frames.push(encodeFrame(FRAME.CLOSE, id, EMPTY_BYTES))
    for (let i = 0; i < frames.length; i += 2) {
      deliver(dc, i + 1 < frames.length ? concatBytes(frames[i], frames[i + 1]) : frames[i])
    }
  }

  const defaultHandler = (req, ctx) => {
    if (req.m === 'hello') {
      const caps = opts.chunkCaps ? ['sha256', 'range', 'chunk.v1'] : ['sha256', 'range']
      ctx.respond(encodeMsg({ ok: true, node: { nodeId: NODE, proto: 'classic', caps }, scope: 'col' }))
    } else if (req.m === 'share.get') {
      ctx.respond(
        encodeMsg({
          ok: true,
          snapshot: {
            version: '0123456789abcdef',
            collections: [{ name: 'col', entries: [{ path: 'dir/a.bin', sha: SHA, size: CONTENT.length }] }],
          },
        }),
      )
    } else if (req.m === 'blob.open') {
      const off = req.p.off || 0
      const want = req.p.n > 0 ? Math.min(req.p.n, CONTENT.length - off) : CONTENT.length - off
      const header = encodeMsg({ ok: true, sha: req.p.sha, size: CONTENT.length, off, n: want })
      ctx.respond(concatBytes(header, CONTENT.subarray(off, off + want)))
    } else if (req.m === 'x.chunk.manifest') {
      const after = req.p.after || 0
      const end = Math.min(after + 2, CHUNKS.length)
      ctx.respond(
        encodeMsg({
          ok: true,
          fileSha: req.p.fileSha,
          size: CONTENT.length,
          chunkSize: CHUNK_SIZE,
          chunkCount: CHUNKS.length,
          chunks: CHUNKS.slice(after, end),
          next: end,
        }),
      )
    } else if (req.m === 'x.chunk.open') {
      const idx = req.p.idx
      const ch = CHUNKS[idx]
      if (!ch) {
        ctx.respond(encodeMsg({ ok: false, code: 'NOT_FOUND', msg: 'chunk not found' }))
      } else {
        const header = encodeMsg({ ok: true, fileSha: req.p.fileSha, idx, sha: ch.sha, size: ch.n })
        ctx.respond(concatBytes(header, CONTENT.subarray(ch.off, ch.off + ch.n)))
      }
    } else if (req.m === 'ping') {
      ctx.respond(encodeMsg({ ok: true, t: Date.now() * 1e6 }))
    } else {
      ctx.respond(encodeMsg({ ok: false, code: 'UNSUPPORTED', msg: 'unknown method ' + req.m }))
    }
  }

  const fromClient = (dc, bytes) => {
    if (!decoder) decoder = new FrameDecoder()
    for (const f of decoder.push(bytes)) {
      if (f.type === FRAME.OPEN) {
        streams.set(f.id, { buf: EMPTY_BYTES })
        continue
      }
      if (f.type === FRAME.CLOSE) {
        streams.delete(f.id)
        continue
      }
      if (f.type === FRAME.PING) {
        deliver(dc, encodeFrame(FRAME.PONG, f.id, f.payload))
        continue
      }
      if (f.type !== FRAME.DATA) continue
      let st = streams.get(f.id)
      if (!st) {
        st = { buf: EMPTY_BYTES }
        streams.set(f.id, st)
      }
      st.buf = concatBytes(st.buf, f.payload)
      if (st.buf.length < 4) continue
      const len = new DataView(st.buf.buffer, st.buf.byteOffset, 4).getUint32(0)
      if (st.buf.length < 4 + len) continue
      const body = st.buf.slice(4, 4 + len)
      st.buf = st.buf.slice(4 + len)
      const req = JSON.parse(new TextDecoder().decode(body))
      requests.push(req)
      const ctx = { id: f.id, dc, respond: (parts) => respond(dc, f.id, parts) }
      if (opts.override && opts.override(req, ctx)) continue
      defaultHandler(req, ctx)
    }
  }

  class FakeDC {
    constructor(label, options) {
      this.label = label
      this.options = options
      this.readyState = 'connecting'
      this.binaryType = 'blob'
      this.onopen = null
      this.onmessage = null
      this.onclose = null
      this.onerror = null
      this.ctlReady = false
      this.ctlInit = null
      dcs.push(this)
    }
    send(data) {
      if (!this.ctlReady) {
        const txt = typeof data === 'string' ? data : new TextDecoder().decode(data instanceof Uint8Array ? data : new Uint8Array(data))
        const init = JSON.parse(txt)
        if (!init || init.type !== 'init' || init.proto !== 'classic') throw new Error('bad ctl init: ' + txt)
        this.ctlInit = init
        this.ctlReady = true
        const reply = new TextEncoder().encode(JSON.stringify({ type: 'init', proto: 'classic' })).buffer
        if (this.onmessage) this.onmessage({ data: reply })
        return
      }
      fromClient(this, data)
    }
    close() {
      if (this.readyState === 'closed') return
      this.readyState = 'closed'
      if (this.onclose) this.onclose({})
    }
  }

  class FakePC {
    constructor(cfg) {
      this.cfg = cfg
      this.connectionState = 'new'
      this.localDescription = null
      this.remoteDescription = null
      this.candidates = []
      this.closed = false
      this.dc = null
      this.onicecandidate = null
      this.onconnectionstatechange = null
      pcs.push(this)
    }
    createDataChannel(label, options) {
      this.dc = new FakeDC(label, options)
      return this.dc
    }
    async createOffer() {
      return { type: 'offer', sdp: 'v=0\r\nfake-offer-sdp' }
    }
    async setLocalDescription(d) {
      this.localDescription = d
    }
    async setRemoteDescription(d) {
      this.remoteDescription = d
      if (d && d.type === 'answer') {
        setTimeout(() => {
          const dc = this.dc
          if (dc && dc.readyState === 'connecting') {
            dc.readyState = 'open'
            if (dc.onopen) dc.onopen({})
          }
        }, 0)
      }
    }
    async addIceCandidate(c) {
      this.candidates.push(c)
    }
    close() {
      this.closed = true
      this.connectionState = 'closed'
      if (this.dc) this.dc.close()
    }
  }

  class FakeWS {
    constructor(url) {
      this.url = url
      this.readyState = 0
      this.sent = []
      this.closed = false
      this.onmessage = null
      this.onclose = null
      this.onerror = null
      ws = this
      log.wsUrls.push(url)
      if (!opts.manualOpen) setTimeout(() => this._serverOpen(), 0)
    }
    send(text) {
      const msg = JSON.parse(text)
      this.sent.push(msg)
      if (msg.type === 'OFFER') {
        log.offers.push(msg)
        const connId = msg.payload.connectionId
        setTimeout(() => {
          // 先发来自错误 nodeID 的假 ANSWER（必须被 pin 掉），再发早到的 CANDIDATE + 真 ANSWER
          this._recv({ type: 'ANSWER', src: 'ffffffffffffffffffffffffffffffff', payload: { type: 'data', connectionId: connId, sdp: { type: 'answer', sdp: 'evil' } } })
          this._recv({
            type: 'CANDIDATE',
            src: NODE,
            payload: {
              type: 'data',
              connectionId: connId,
              candidate: { candidate: 'candidate:server 1 udp 1 10.0.0.1 5000 typ host', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: 'srv' },
            },
          })
          this._recv({ type: 'ANSWER', src: NODE, payload: { type: 'data', connectionId: connId, sdp: { type: 'answer', sdp: 'v=0\r\nfake-answer-sdp' } } })
        }, 0)
      } else if (msg.type === 'HEARTBEAT') {
        log.heartbeat++
      }
    }
    close() {
      this.closed = true
      this.readyState = 3
    }
    _recv(obj) {
      if (this.onmessage) this.onmessage({ data: JSON.stringify(obj) })
    }
    _serverOpen() {
      this.readyState = 1
      if (this.onmessage) this.onmessage({ data: JSON.stringify({ type: 'OPEN' }) })
    }
  }

  return {
    WebSocketImpl: FakeWS,
    RTCPeerConnectionImpl: FakePC,
    log,
    requests,
    pcs,
    dcs,
    get ws() {
      return ws
    },
  }
}

function readAll(readable) {
  const reader = readable.getReader()
  const chunks = []
  return (async () => {
    for (;;) {
      const { value, done } = await reader.read()
      if (done) break
      chunks.push(value)
    }
    return cat(...chunks)
  })()
}

describe('client/findEntry', () => {
  const snap = {
    version: 'v',
    collections: [
      { name: 'col', entries: [{ path: 'dir/a.bin', sha: 'a'.repeat(64), size: 10 }] },
      { name: 'col2', entries: [] },
    ],
  }
  it('命中 collection/entrypath', () => {
    assert.deepEqual(findEntry(snap, 'col/dir/a.bin'), { collection: 'col', path: 'dir/a.bin', sha: 'a'.repeat(64), size: 10 })
  })
  it('格式错 / 缺条目 → NOT_FOUND', () => {
    for (const p of ['col', 'dir/a.bin', 'col/', '/a', 'nope/dir/a.bin', 'col/dir/b.bin', 'col2/dir/a.bin', '']) {
      assert.throws(() => findEntry(snap, p), (e) => e.code === 'NOT_FOUND', `path=${p}`)
    }
  })
})

describe('client/connect 全链路（伪服务端）', () => {
  it('connect → hello → share → open(off=0/6) → save → ping → close', async () => {
    const h = makeHarness()
    const { env, files } = makeFileEnv()
    const progress = []
    const client = await connect(URI, {
      onProgress: (p) => progress.push(p),
      WebSocket: h.WebSocketImpl,
      RTCPeerConnection: h.RTCPeerConnectionImpl,
      env,
    })

    // 信令 URL 与 OFFER 形状
    assert.ok(h.log.wsUrls[0].startsWith('wss://signal.example.com/peerjs?key=peerjs&id=web-'))
    assert.equal(h.log.offers.length, 1)
    assert.equal(h.log.offers[0].dst, NODE)
    assert.equal(h.log.offers[0].payload.metadata, 'p2pd/1;proto=classic')
    assert.equal(h.log.offers[0].payload.type, 'data')
    assert.equal(h.log.offers[0].payload.label, 'ctl')
    assert.equal(h.log.offers[0].payload.sdp.sdp, 'v=0\r\nfake-offer-sdp')
    assert.equal(h.dcs[0].label, 'ctl')
    assert.deepEqual(h.dcs[0].options, { ordered: true })
    assert.deepEqual(h.dcs[0].ctlInit, { type: 'init', proto: 'classic' })
    // 错误 nodeID 的 ANSWER 被 pin 掉 → remoteDescription 是真实 answer；候选只有 server 那条
    assert.deepEqual(h.pcs[0].remoteDescription, { type: 'answer', sdp: 'v=0\r\nfake-answer-sdp' })
    assert.equal(h.pcs[0].candidates.length, 1)
    assert.equal(h.pcs[0].candidates[0].candidate, 'candidate:server 1 udp 1 10.0.0.1 5000 typ host')

    // hello
    assert.equal(client.node.nodeId, NODE)
    assert.equal(client.node.proto, 'classic')
    assert.equal(client.scope, 'col')
    const hello = h.requests.find((r) => r.m === 'hello')
    assert.equal(hello.v, 1)
    assert.deepEqual(hello.p, { v: 1, caps: ['sha256', 'range', 'chunk.v1'], token: TOKEN })
    assert.ok(progress.some((p) => p.phase === 'connect' && p.step === 'signal'))
    assert.ok(progress.some((p) => p.phase === 'connect' && p.step === 'rtc'))
    assert.ok(progress.some((p) => p.phase === 'hello' && p.done === true))

    // share
    const snap = await client.share()
    assert.equal(snap.version, '0123456789abcdef')
    assert.deepEqual(findEntry(snap, 'col/dir/a.bin'), { collection: 'col', path: 'dir/a.bin', sha: SHA, size: CONTENT.length })
    assert.ok(progress.some((p) => p.phase === 'share' && p.done === true && p.collections === 1))

    // open（off=0）
    assert.deepEqual(await readAll(await client.open('col/dir/a.bin')), CONTENT)
    // open（off=6 续传起点）
    assert.deepEqual(await readAll(await client.open('col/dir/a.bin', { off: 6 })), CONTENT.subarray(6))
    const blobReqs = h.requests.filter((r) => r.m === 'blob.open')
    assert.equal(blobReqs.length, 2)
    assert.deepEqual(blobReqs[0].p, { sha: SHA, off: 0, n: 0 })
    assert.deepEqual(blobReqs[1].p, { sha: SHA, off: 6, n: 0 })
    // off 越界 → RANGE（不发请求）
    await assert.rejects(() => client.open('col/dir/a.bin', { off: 9999 }), (e) => e.code === 'RANGE')
    // 不存在 → NOT_FOUND
    await assert.rejects(() => client.open('col/dir/nope.bin'), (e) => e.code === 'NOT_FOUND')

    // save
    const res = await client.save('col/dir/a.bin', { name: 'renamed.bin', onProgress: (p) => progress.push(p) })
    assert.deepEqual(res, { bytes: CONTENT.length, shaOk: true })
    assert.equal(files.length, 1)
    assert.equal(files[0].name, 'renamed.bin')
    assert.equal(files[0].closed, true)
    assert.equal(files[0].aborted, false)
    assert.deepEqual(cat(...files[0].chunks), CONTENT)
    assert.ok(progress.some((p) => p.phase === 'download' && p.name === 'renamed.bin' && p.path === 'col/dir/a.bin'))
    assert.ok(progress.some((p) => p.phase === 'done' && p.shaOk === true && p.done === CONTENT.length))

    // ping
    const rtt = await client.ping()
    assert.equal(typeof rtt, 'number')
    assert.ok(rtt >= 0)

    // close
    client.close()
    assert.equal(client.closed, true)
    assert.equal(h.pcs[0].closed, true)
    assert.equal(h.ws.closed, true)
    await assert.rejects(() => client.share(), (e) => e.code === 'ERR_CLOSED')
  })

  it('invite 没有 s=（信令地址）→ connect 直接 ERR_NO_SIGNAL，不开 WS', async () => {
    const h = makeHarness()
    await assert.rejects(
      () => connect(`p2pdrive://${NODE}?t=${TOKEN}`, { WebSocket: h.WebSocketImpl, RTCPeerConnection: h.RTCPeerConnectionImpl }),
      (e) => e.code === 'ERR_NO_SIGNAL',
    )
    assert.equal(h.log.wsUrls.length, 0)
  })

  it('hello 被拒（ok:false UNAUTHORIZED）→ connect reject，并关闭 WS/PC', async () => {
    const h = makeHarness({
      override: (req, ctx) => {
        if (req.m !== 'hello') return false
        ctx.respond(encodeMsg({ ok: false, code: 'UNAUTHORIZED', msg: 'bad token' }))
        return true
      },
    })
    await assert.rejects(
      () => connect(URI, { WebSocket: h.WebSocketImpl, RTCPeerConnection: h.RTCPeerConnectionImpl, env: makeFileEnv().env }),
      (e) => e.code === 'UNAUTHORIZED' && e.method === 'hello',
    )
    assert.equal(h.ws.closed, true)
    assert.equal(h.pcs[0].closed, true)
  })

  it('save: 服务端返回同长度但被篡改的字节 → ERR_SHA_MISMATCH，abort 不提交', async () => {
    const h = makeHarness({
      override: (req, ctx) => {
        if (req.m !== 'blob.open') return false
        const bad = new Uint8Array(CONTENT)
        bad[0] ^= 0xff
        ctx.respond(concatBytes(encodeMsg({ ok: true, sha: req.p.sha, size: bad.length, off: 0, n: bad.length }), bad))
        return true
      },
    })
    const { env, files } = makeFileEnv()
    const client = await connect(URI, { WebSocket: h.WebSocketImpl, RTCPeerConnection: h.RTCPeerConnectionImpl, env })
    await assert.rejects(() => client.save('col/dir/a.bin'), (e) => e.code === 'ERR_SHA_MISMATCH')
    assert.equal(files.length, 1)
    assert.equal(files[0].aborted, true)
    assert.equal(files[0].closed, false)
    client.close()
  })

  it('blob.open 返回错误信封（RANGE）→ open 的 ReadableStream 读出错', async () => {
    const h = makeHarness({
      override: (req, ctx) => {
        if (req.m !== 'blob.open') return false
        ctx.respond(encodeMsg({ ok: false, code: 'RANGE', msg: 'off out of range' }))
        return true
      },
    })
    const client = await connect(URI, { WebSocket: h.WebSocketImpl, RTCPeerConnection: h.RTCPeerConnectionImpl, env: makeFileEnv().env })
    assert.equal(client.closed, false)
    await assert.rejects(() => client.open('col/dir/a.bin'), (e) => e.code === 'RANGE')
    client.close()
  })

  it('DataChannel 中途关闭 → 后续调用 ERR_CLOSED', async () => {
    const h = makeHarness()
    const client = await connect(URI, { WebSocket: h.WebSocketImpl, RTCPeerConnection: h.RTCPeerConnectionImpl, env: makeFileEnv().env })
    await client.share()
    h.dcs[0].close()
    await assert.rejects(() => client.share(), (e) => e.code === 'ERR_CLOSED')
  })

  it('节点声明 chunk.v1：open / save 走 x.chunk.manifest + x.chunk.open，逐块校验', async () => {
    const h = makeHarness({ chunkCaps: true })
    const { env, files } = makeFileEnv()
    const progress = []
    const client = await connect(URI, {
      WebSocket: h.WebSocketImpl,
      RTCPeerConnection: h.RTCPeerConnectionImpl,
      env,
    })
    assert.equal(client.supportsChunks, true)
    assert.equal(client.hasCap('chunk.v1'), true)

    const got = await readAll(await client.open('col/dir/a.bin'))
    assert.deepEqual(got, CONTENT)
    assert.equal(h.requests.filter((r) => r.m === 'blob.open').length, 0)
    assert.ok(h.requests.some((r) => r.m === 'x.chunk.manifest'))
    assert.equal(h.requests.filter((r) => r.m === 'x.chunk.open').length, CHUNKS.length)

    // off>0 仍走 blob.open range
    const tail = await readAll(await client.open('col/dir/a.bin', { off: 6 }))
    assert.deepEqual(tail, CONTENT.subarray(6))
    assert.ok(h.requests.some((r) => r.m === 'blob.open' && r.p.off === 6))

    const res = await client.save('col/dir/a.bin', { name: 'chunked.bin', onProgress: (p) => progress.push(p) })
    assert.deepEqual(res, { bytes: CONTENT.length, shaOk: true })
    assert.equal(files.length, 1)
    assert.equal(files[0].name, 'chunked.bin')
    assert.deepEqual(cat(...files[0].chunks), CONTENT)
    assert.ok(progress.some((p) => p.phase === 'download' && p.mode === 'chunk' && p.chunkCount === CHUNKS.length && p.path === 'col/dir/a.bin'))
    assert.ok(progress.some((p) => p.phase === 'done' && p.mode === 'chunk' && p.shaOk === true))
    client.close()
  })

  it('chunk.v1 某块首次截断 → 自动重试同块成功，不 abort、不吐半块', async () => {
    let first = true
    const h = makeHarness({
      chunkCaps: true,
      override: (req, ctx) => {
        if (req.m !== 'x.chunk.open' || req.p.idx !== 1 || !first) return false
        first = false
        const ch = CHUNKS[1]
        const header = encodeMsg({ ok: true, fileSha: req.p.fileSha, idx: 1, sha: ch.sha, size: ch.n })
        ctx.respond(concatBytes(header, CONTENT.subarray(ch.off, ch.off + Math.max(0, ch.n - 1))))
        return true
      },
    })
    const { env, files } = makeFileEnv()
    const client = await connect(URI, {
      WebSocket: h.WebSocketImpl,
      RTCPeerConnection: h.RTCPeerConnectionImpl,
      env,
      chunkRetryBaseMs: 0,
    })
    const res = await client.save('col/dir/a.bin', { name: 'retry.bin' })
    assert.deepEqual(res, { bytes: CONTENT.length, shaOk: true })
    assert.equal(files.length, 1)
    assert.equal(files[0].aborted, false)
    assert.equal(files[0].closed, true)
    assert.deepEqual(cat(...files[0].chunks), CONTENT)
    assert.deepEqual(files[0].chunks.map((c) => c.length), CHUNKS.map((c) => c.n))
    assert.equal(h.requests.filter((r) => r.m === 'x.chunk.open' && r.p.idx === 1).length, 2)
    client.close()
  })

  it('chunk.v1 下载中途 DataChannel 断开 → 自动重连并从下一块续传，不重复已完成块', async () => {
    let dropped = false
    const h = makeHarness({
      chunkCaps: true,
      override: (req, ctx) => {
        if (req.m === 'x.chunk.open' && req.p.idx === 1 && !dropped) {
          dropped = true
          setTimeout(() => ctx.dc.close(), 0)
          return true
        }
        return false
      },
    })
    const { env, files } = makeFileEnv()
    const progress = []
    const client = await connect(URI, {
      WebSocket: h.WebSocketImpl,
      RTCPeerConnection: h.RTCPeerConnectionImpl,
      env,
      chunkRetryBaseMs: 0,
      reconnectBaseMs: 0,
    })
    const res = await client.save('col/dir/a.bin', {
      name: 'resume.bin',
      onProgress: (p) => progress.push(p),
    })
    assert.deepEqual(res, { bytes: CONTENT.length, shaOk: true })
    assert.equal(files.length, 1)
    assert.equal(files[0].aborted, false)
    assert.equal(files[0].closed, true)
    assert.deepEqual(cat(...files[0].chunks), CONTENT)
    // 第 0 块只拉一次；第 1 块首次断开后重连再拉一次
    assert.equal(h.requests.filter((r) => r.m === 'x.chunk.open' && r.p.idx === 0).length, 1)
    assert.equal(h.requests.filter((r) => r.m === 'x.chunk.open' && r.p.idx === 1).length, 2)
    assert.ok(progress.some((p) => p.phase === 'reconnect' && p.attempt === 1))
    assert.ok(h.dcs.length >= 2)
    client.close()
  })

  it('chunk.v1 断线重连后 entry sha 变了 → ERR_ENTRY_CHANGED 并 abort 临时写', async () => {
    let dropped = false
    let shareCalls = 0
    const h = makeHarness({
      chunkCaps: true,
      override: (req, ctx) => {
        if (req.m === 'share.get') {
          shareCalls += 1
          if (shareCalls >= 2) {
            ctx.respond(
              encodeMsg({
                ok: true,
                snapshot: {
                  version: 'changed',
                  collections: [{ name: 'col', entries: [{ path: 'dir/a.bin', sha: 'f'.repeat(64), size: CONTENT.length }] }],
                },
              }),
            )
            return true
          }
        }
        if (req.m === 'x.chunk.open' && req.p.idx === 1 && !dropped) {
          dropped = true
          setTimeout(() => ctx.dc.close(), 0)
          return true
        }
        return false
      },
    })
    const { env, files } = makeFileEnv()
    const client = await connect(URI, {
      WebSocket: h.WebSocketImpl,
      RTCPeerConnection: h.RTCPeerConnectionImpl,
      env,
      chunkRetryBaseMs: 0,
      reconnectBaseMs: 0,
    })
    await assert.rejects(() => client.save('col/dir/a.bin'), (e) => e.code === 'ERR_ENTRY_CHANGED')
    assert.equal(files.length, 1)
    assert.equal(files[0].aborted, true)
    client.close()
  })

  it('chunk.v1 某块字节被篡改 → 重试到上限后 reject ERR_SHA_MISMATCH 并 abort', async () => {
    const h = makeHarness({
      chunkCaps: true,
      override: (req, ctx) => {
        if (req.m !== 'x.chunk.open' || req.p.idx !== 1) return false
        const ch = CHUNKS[1]
        const bad = new Uint8Array(CONTENT.subarray(ch.off, ch.off + ch.n))
        bad[0] ^= 0xff
        const header = encodeMsg({ ok: true, fileSha: req.p.fileSha, idx: 1, sha: ch.sha, size: ch.n })
        ctx.respond(concatBytes(header, bad))
        return true
      },
    })
    const { env, files } = makeFileEnv()
    const client = await connect(URI, {
      WebSocket: h.WebSocketImpl,
      RTCPeerConnection: h.RTCPeerConnectionImpl,
      env,
      chunkRetryBaseMs: 0,
    })
    await assert.rejects(() => client.save('col/dir/a.bin'), (e) => e.code === 'ERR_SHA_MISMATCH')
    assert.equal(files.length, 1)
    assert.equal(files[0].aborted, true)
    assert.equal(h.requests.filter((r) => r.m === 'x.chunk.open' && r.p.idx === 1).length, 3)
    client.close()
  })

  it('节点声明 chunk.v1 但 x.chunk.manifest → UNSUPPORTED 时回退 blob.open', async () => {
    const h = makeHarness({
      chunkCaps: true,
      override: (req, ctx) => {
        if (req.m !== 'x.chunk.manifest') return false
        ctx.respond(encodeMsg({ ok: false, code: 'UNSUPPORTED', msg: 'chunk disabled' }))
        return true
      },
    })
    const client = await connect(URI, { WebSocket: h.WebSocketImpl, RTCPeerConnection: h.RTCPeerConnectionImpl, env: makeFileEnv().env })
    const got = await readAll(await client.open('col/dir/a.bin'))
    assert.deepEqual(got, CONTENT)
    assert.ok(h.requests.some((r) => r.m === 'blob.open'))
    client.close()
  })
})

describe('client/resume（P1b 刷新后续传）', () => {
  const connectOpts = (h, env) => ({
    WebSocket: h.WebSocketImpl,
    RTCPeerConnection: h.RTCPeerConnectionImpl,
    env,
    chunkRetryBaseMs: 0,
    reconnectBaseMs: 0,
  })

  it('未完成任务刷新后续传：只拉未完成块，staged 完成后导出并清理暂存', async () => {
    const store = makeMemoryResumeStore()
    const { env: fileEnv, files } = makeFileEnv()
    const env = { ...fileEnv, resumeStore: store }
    let failOnce = true
    let h = makeHarness({
      chunkCaps: true,
      override: (req, ctx) => {
        if (req.m === 'x.chunk.open' && req.p.idx === 1 && failOnce) {
          failOnce = false
          ctx.respond(encodeMsg({ ok: false, code: 'INTERNAL', msg: 'interrupted' }))
          return true
        }
        return false
      },
    })
    let client = await connect(URI, connectOpts(h, env))
    await assert.rejects(() => client.save('col/dir/a.bin', { name: 'resume.bin', resume: true }), (e) => e.code === 'INTERNAL')
    assert.equal(h.requests.filter((r) => r.m === 'x.chunk.open' && r.p.idx === 0).length, 1)
    let pending = await client.listPending()
    assert.equal(pending.length, 1)
    assert.equal(pending[0].state, 'downloading')
    assert.equal(pending[0].done, CHUNK_SIZE)
    assert.equal(pending[0].mode, 'chunk')
    assert.equal(files.length, 0, '暂存阶段不应提前写用户文件')
    client.close()

    // 模拟刷新/重开页面：新 Client、同一 OPFS/IndexedDB store
    h = makeHarness({ chunkCaps: true })
    client = await connect(URI, connectOpts(h, env))
    pending = await client.listPending()
    assert.equal(pending.length, 1)
    assert.equal(pending[0].state, 'downloading')
    assert.equal(pending[0].done, CHUNK_SIZE)
    const progress = []
    const res = await client.save('col/dir/a.bin', {
      name: 'resume.bin',
      resume: true,
      onProgress: (p) => progress.push(p),
    })
    assert.equal(res.staged, true)
    assert.equal(res.complete, true)
    assert.equal(res.bytes, CONTENT.length)
    assert.equal(res.shaOk, true)
    assert.equal(h.requests.filter((r) => r.m === 'x.chunk.open' && r.p.idx === 0).length, 0, '不应重复拉已完成块')
    assert.equal(h.requests.filter((r) => r.m === 'x.chunk.open' && r.p.idx === 1).length, 1)
    assert.ok(progress.some((p) => p.phase === 'staged' && p.complete === true))
    pending = await client.listPending()
    assert.equal(pending[0].state, 'complete')

    const exported = await client.exportPending('col/dir/a.bin', { name: 'resume.bin' })
    assert.equal(exported.bytes, CONTENT.length)
    assert.equal(exported.via, 'fsa')
    assert.equal(files.length, 1)
    assert.equal(files[0].closed, true)
    assert.equal(files[0].aborted, false)
    assert.deepEqual(cat(...files[0].chunks), CONTENT)
    assert.equal((await client.listPending()).length, 0, '导出成功后应清理暂存')
    client.close()
  })

  it('已校验完成任务刷新后直接保存文件，不重新拉块；blob 模式也支持暂存', async () => {
    const store = makeMemoryResumeStore()
    const { env: fileEnv, files } = makeFileEnv()
    const env = { ...fileEnv, resumeStore: store }
    let h = makeHarness({ chunkCaps: true })
    let client = await connect(URI, connectOpts(h, env))
    const first = await client.save('col/dir/a.bin', { name: 'done.bin', resume: true })
    assert.equal(first.staged, true)
    assert.equal(h.requests.filter((r) => r.m === 'x.chunk.open').length, CHUNKS.length)
    client.close()

    h = makeHarness({ chunkCaps: true })
    client = await connect(URI, connectOpts(h, env))
    const pending = await client.listPending()
    assert.equal(pending.length, 1)
    assert.equal(pending[0].state, 'complete')
    const again = await client.save('col/dir/a.bin', { name: 'done.bin', resume: true })
    assert.equal(again.complete, true)
    assert.equal(again.resumed, true)
    assert.equal(h.requests.filter((r) => r.m === 'x.chunk.open').length, 0, '完成任务刷新后应直接导出')
    const exported = await client.exportPending('col/dir/a.bin', { name: 'done.bin' })
    assert.equal(exported.bytes, CONTENT.length)
    assert.deepEqual(cat(...files[0].chunks), CONTENT)
    assert.equal((await client.listPending()).length, 0)
    client.close()

    const store2 = makeMemoryResumeStore()
    const { env: fileEnv2, files: files2 } = makeFileEnv()
    const env2 = { ...fileEnv2, resumeStore: store2 }
    const h2 = makeHarness({ chunkCaps: false })
    const c2 = await connect(URI, connectOpts(h2, env2))
    const stagedBlob = await c2.save('col/dir/a.bin', { name: 'blob.bin', resume: true })
    assert.equal(stagedBlob.staged, true)
    assert.equal(stagedBlob.complete, true)
    const pendingBlob = await c2.listPending()
    assert.equal(pendingBlob[0].mode, 'blob')
    await c2.exportPending('col/dir/a.bin', { name: 'blob.bin' })
    assert.deepEqual(cat(...files2[0].chunks), CONTENT)
    assert.equal((await c2.listPending()).length, 0)
    c2.close()
  })

  it('条目 sha 变化时清掉旧暂存并从 0 重新开始', async () => {
    const store = makeMemoryResumeStore()
    const { env: fileEnv } = makeFileEnv()
    const env = { ...fileEnv, resumeStore: store }
    let failOnce = true
    let h = makeHarness({
      chunkCaps: true,
      override: (req, ctx) => {
        if (req.m === 'x.chunk.open' && req.p.idx === 1 && failOnce) {
          failOnce = false
          ctx.respond(encodeMsg({ ok: false, code: 'INTERNAL', msg: 'stop' }))
          return true
        }
        return false
      },
    })
    let client = await connect(URI, connectOpts(h, env))
    await assert.rejects(() => client.save('col/dir/a.bin', { resume: true }), (e) => e.code === 'INTERNAL')
    const oldTask = Array.from(store.tasks.values())[0]
    assert.equal(oldTask.done, CHUNK_SIZE)
    const oldPartName = oldTask.partName
    assert.equal(store.parts.get(oldPartName).length, CHUNK_SIZE)
    client.close()

    const newSha = 'b'.repeat(64)
    h = makeHarness({
      chunkCaps: true,
      override: (req, ctx) => {
        if (req.m === 'share.get') {
          ctx.respond(
            encodeMsg({
              ok: true,
              snapshot: {
                version: 'v2',
                collections: [{ name: 'col', entries: [{ path: 'dir/a.bin', sha: newSha, size: CONTENT.length }] }],
              },
            }),
          )
          return true
        }
        if (req.m === 'x.chunk.open') {
          ctx.respond(encodeMsg({ ok: false, code: 'INTERNAL', msg: 'stop2' }))
          return true
        }
        return false
      },
    })
    client = await connect(URI, connectOpts(h, env))
    await assert.rejects(() => client.save('col/dir/a.bin', { resume: true }), (e) => e.code === 'INTERNAL')
    const pending = await client.listPending()
    assert.equal(pending.length, 1)
    assert.equal(pending[0].sha, newSha)
    assert.equal(pending[0].done, 0)
    assert.equal(store.parts.get(oldPartName).length, 0, '旧暂存字节应已清空')
    client.close()
  })

  it('deletePending 删除暂存任务和 .part', async () => {
    const store = makeMemoryResumeStore()
    const { env: fileEnv } = makeFileEnv()
    const env = { ...fileEnv, resumeStore: store }
    const h = makeHarness({ chunkCaps: true })
    const client = await connect(URI, connectOpts(h, env))
    await client.save('col/dir/a.bin', { name: 'del.bin', resume: true })
    const pending = await client.listPending()
    assert.equal(pending.length, 1)
    assert.equal(await client.deletePending('col/dir/a.bin'), true)
    assert.equal((await client.listPending()).length, 0)
    assert.equal(store.parts.size, 0)
    client.close()
  })
})