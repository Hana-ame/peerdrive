// index.js — connect(uri, opts) → Client（web/sdk facade，见 docs/spec/modules.md §9）。
//   const client = await connect('p2pdrive://<nodeID>?s=...&t=...', { onProgress })
//   client.node / client.scope / client.share() / client.open(path, {off}) / client.save(path, {name, onProgress}) / client.close()
import { parseInvite } from './invite.js'
import { buildSignalUrl, Signaling } from './signal.js'
import { establish, ctlHandshake, randomId } from './rtc.js'
import { Mux } from './mux.js'
import { RpcClient, CHUNK_CAP } from './rpc.js'
import { SdkError, ERR } from './errors.js'
import { Sha256 } from './sha256.js'
import { saveStream } from './save.js'

export { parseInvite, SdkError, buildSignalUrl, Mux, RpcClient, CHUNK_CAP }
export { ctlHandshake, CTL_LABEL, CTL_INIT } from './rtc.js'
export { Sha256, sha256Hex } from './sha256.js'
export { saveStream } from './save.js'

function baseName(p) {
  const s = String(p || '')
  const i = s.lastIndexOf('/')
  return i >= 0 ? s.slice(i + 1) : s
}

/** findEntry(snapshot, 'collection/entrypath') -> { collection, path, sha, size }（path 是合集内相对路径）。 */
export function findEntry(snapshot, path) {
  const s = String(path || '')
  const i = s.indexOf('/')
  if (i <= 0 || i === s.length - 1) throw new SdkError(ERR.NOT_FOUND, `path must look like "collection/entrypath": "${s}"`)
  const col = s.slice(0, i)
  const ep = s.slice(i + 1)
  const collections = (snapshot && Array.isArray(snapshot.collections) && snapshot.collections) || []
  const c = collections.find((x) => x && x.name === col)
  const e = c && Array.isArray(c.entries) ? c.entries.find((x) => x && x.path === ep) : null
  if (!e) throw new SdkError(ERR.NOT_FOUND, `entry not found: "${s}"`)
  return { collection: col, path: e.path, sha: e.sha, size: Number(e.size) || 0 }
}

/**
 * connect(uri, opts) -> Promise<Client>
 * opts: {
 *   onProgress?,            // ({phase:'connect'|'hello'|'share'|'download'|'done'|'closed', ...})
 *   token? / invite.token   // 来自 invite 的 t=
 *   caps?,                  // hello caps，默认 ['sha256','range','chunk.v1']
 *   iceServers?,            // 覆盖默认 STUN 列表
 *   env?,                   // 注入 saveStream 环境（测试用）
 *   WebSocket?, RTCPeerConnection?,   // 注入实现（测试用）
 *   signalTimeoutMs?, connectTimeoutMs?, heartbeatMs?, peerId?, signalToken?, connectionId?, metadata?
 *   chunkMaxAttempts?, chunkRetryBaseMs?, chunkIdleTimeoutMs?
 *                           // chunk.v1 单块重试/超时（默认 3 次尝试、300ms 退避基数、30s 空闲超时）
 * }
 */
export async function connect(uri, opts = {}) {
  const onProgress = typeof opts.onProgress === 'function' ? opts.onProgress : null
  const emit = (p) => {
    if (!onProgress) return
    try {
      onProgress(p)
    } catch {}
  }
  const invite = typeof uri === 'string' ? parseInvite(uri) : uri
  if (!invite || typeof invite !== 'object' || typeof invite.nodeId !== 'string') {
    throw new SdkError(ERR.INVITE, 'connect: uri must be a p2pdrive:// invite')
  }
  if (!invite.signal) {
    throw new SdkError(ERR.NO_SIGNAL, 'invite has no signaling address (s=); a browser cannot dial directly (d=)')
  }

  const peerId = opts.peerId || 'web-' + randomId(8)
  const signalToken = opts.signalToken || randomId(8)
  const url = buildSignalUrl(invite.signal, { id: peerId, token: signalToken })
  emit({ phase: 'connect', step: 'signal', nodeId: invite.nodeId })
  const signaling = new Signaling(url, {
    WebSocketImpl: opts.WebSocket,
    heartbeatMs: opts.heartbeatMs,
    openTimeoutMs: opts.signalTimeoutMs,
  })
  await signaling.connect()

  emit({ phase: 'connect', step: 'rtc', nodeId: invite.nodeId })
  let conn
  try {
    conn = await establish({
      signaling,
      nodeId: invite.nodeId,
      iceServers: opts.iceServers,
      timeoutMs: opts.connectTimeoutMs,
      RTCPeerConnectionImpl: opts.RTCPeerConnection,
      connectionId: opts.connectionId,
      metadata: opts.metadata,
    })
  } catch (e) {
    try {
      signaling.close()
    } catch {}
    throw e
  }
  emit({ phase: 'connect', step: 'handshake', nodeId: invite.nodeId })
  try {
    await ctlHandshake(conn.dc, { timeoutMs: opts.handshakeTimeoutMs })
  } catch (e) {
    try {
      conn.close()
    } catch {}
    try {
      signaling.close()
    } catch {}
    throw e
  }
  emit({ phase: 'connect', step: 'open', done: true, nodeId: invite.nodeId })

  const mux = new Mux({
    send: (frame) => {
      if (!conn.dc || conn.dc.readyState === 'closed' || conn.dc.readyState === 'closing') {
        throw new SdkError(ERR.CLOSED, 'data channel is closed')
      }
      conn.dc.send(frame)
    },
  })
  let client = null
  const abortConn = (err) => {
    const e =
      err instanceof SdkError ? err : new SdkError(ERR.CLOSED, String((err && err.message) || err || 'data channel closed'))
    try {
      mux.close(e)
    } catch {}
    if (client) client._abort(e)
  }
  conn.dc.onmessage = (ev) => {
    const data = ev && ev.data
    if (data && typeof data.arrayBuffer === 'function') {
      data.arrayBuffer().then(
        (ab) => {
          try {
            mux.handleData(ab)
          } catch (err) {
            abortConn(err)
          }
        },
        (err) => abortConn(err),
      )
      return
    }
    try {
      mux.handleData(data)
    } catch (err) {
      abortConn(err)
    }
  }
  conn.dc.onclose = () => {
    abortConn(new SdkError(ERR.CLOSED, 'data channel closed'))
  }

  const rpc = new RpcClient(mux, { token: invite.token || '', caps: opts.caps })
  emit({ phase: 'hello', nodeId: invite.nodeId })
  try {
    await rpc.hello()
  } catch (e) {
    try {
      mux.close(e)
    } catch {}
    try {
      conn.close()
    } catch {}
    try {
      signaling.close()
    } catch {}
    throw e
  }
  client = new Client({ invite, rpc, mux, conn, signaling, opts, emit, peerId })
  emit({ phase: 'hello', done: true, nodeId: invite.nodeId, node: client.node, scope: client.scope })
  return client
}

const MAX_CHUNK_BYTES = 1 << 20 // 与 core.ChunkSize 一致：单块缓冲上限 1 MiB
const CHUNK_MAX_ATTEMPTS = 3
const CHUNK_RETRY_BASE_MS = 300
const CHUNK_IDLE_TIMEOUT_MS = 30000

function isRetryableChunkError(err, rpc) {
  if (!err || (rpc && rpc.closed)) return false
  return (
    err.code === ERR.TIMEOUT ||
    err.code === ERR.TRUNCATED ||
    err.code === ERR.RESET ||
    err.code === ERR.SHA_MISMATCH ||
    err.code === ERR.CLOSED
  )
}

/**
 * ChunkBodyReader：按 manifest 顺序逐块调用 x.chunk.open 的只读流。
 * 每次 read() 只处理一块：先把整块收进 Uint8Array(ch.n)（上限 1 MiB）并校验 header/长度/sha256，
 * 通过后才把整块交给调用方（saveStream 不会看到半块或脏字节）；超时/截断/流错误/块 sha 不符时
 * 自动重试当前 idx（默认最多 3 次尝试）。整条 rpc 连接关闭（rpc.closed）时不重试。
 * null 表示读完；close() 幂等并会中断正在进行的读取/重试等待。
 */
export class ChunkBodyReader {
  constructor(rpc, manifest, opts = {}) {
    this.rpc = rpc
    this.manifest = manifest
    this.idx = 0
    this.closed = false
    this.done = false
    const attempts = Number(opts.maxAttempts)
    this.maxAttempts = Number.isFinite(attempts) && attempts >= 1 ? Math.floor(attempts) : CHUNK_MAX_ATTEMPTS
    const baseMs = Number(opts.retryBaseMs)
    this.retryBaseMs = Number.isFinite(baseMs) && baseMs >= 0 ? baseMs : CHUNK_RETRY_BASE_MS
    const idleMs = Number(opts.idleTimeoutMs)
    this.idleTimeoutMs = Number.isFinite(idleMs) && idleMs >= 0 ? idleMs : CHUNK_IDLE_TIMEOUT_MS
    this._curBody = null
    this._cancelRead = null
    this._cancelSleep = null
    this._cancelTimeout = null
  }

  _timeout(promise, message, onLateResolve) {
    if (!(this.idleTimeoutMs > 0)) return promise
    return new Promise((resolve, reject) => {
      let settled = false
      let timer = null
      const finish = (fn, value) => {
        if (settled) return
        settled = true
        if (timer !== null) clearTimeout(timer)
        if (this._cancelTimeout === cancel) this._cancelTimeout = null
        fn(value)
      }
      const cancel = (err) => finish(reject, err || new SdkError(ERR.CLOSED, 'chunk reader is closed'))
      timer = setTimeout(() => finish(reject, new SdkError(ERR.TIMEOUT, message)), this.idleTimeoutMs)
      this._cancelTimeout = cancel
      Promise.resolve(promise).then(
        (value) => {
          if (!settled) finish(resolve, value)
          else if (typeof onLateResolve === 'function') {
            try {
              onLateResolve(value)
            } catch {}
          }
        },
        (err) => {
          if (!settled) finish(reject, err)
        },
      )
    })
  }

  _sleep(ms) {
    if (!(ms > 0)) return Promise.resolve()
    return new Promise((resolve) => {
      let done = false
      let timer = null
      const finish = () => {
        if (done) return
        done = true
        if (timer !== null) clearTimeout(timer)
        if (this._cancelSleep === finish) this._cancelSleep = null
        resolve()
      }
      timer = setTimeout(finish, ms)
      this._cancelSleep = finish
    })
  }

  async _readChunkOnce(i, ch) {
    const { header, body } = await this._timeout(
      this.rpc.openChunk(this.manifest.fileSha, i),
      `chunk ${i}: open timeout`,
      (res) => {
        if (res && res.body) {
          try {
            res.body.close()
          } catch {}
        }
      },
    )
    if (this.closed) {
      try {
        body.close()
      } catch {}
      throw new SdkError(ERR.CLOSED, 'chunk reader is closed')
    }
    this._curBody = body
    try {
      if (!header || header.sha !== ch.sha || header.size !== ch.n) {
        throw new SdkError(ERR.PROTOCOL, `chunk ${i}: header sha/size mismatch`)
      }
      const buf = new Uint8Array(ch.n)
      const hash = new Sha256()
      let off = 0
      while (off < ch.n) {
        if (this.closed) throw new SdkError(ERR.CLOSED, 'chunk reader is closed')
        const piece = await this._timeout(
          body.read(),
          `chunk ${i}: read timeout after ${off}/${ch.n} bytes`,
        )
        if (piece === null || piece === undefined) {
          throw new SdkError(ERR.TRUNCATED, `chunk ${i}: ended after ${off}/${ch.n} bytes`)
        }
        if (!piece.length) continue
        if (off + piece.length > ch.n) {
          throw new SdkError(ERR.PROTOCOL, `chunk ${i}: body exceeds declared size ${ch.n}`)
        }
        buf.set(piece, off)
        hash.update(piece)
        off += piece.length
      }
      const got = hash.digestHex()
      if (got !== ch.sha) {
        throw new SdkError(ERR.SHA_MISMATCH, `chunk ${i}: sha256 mismatch: got ${got}, want ${ch.sha}`)
      }
      return buf
    } finally {
      if (this._curBody === body) this._curBody = null
      try {
        body.close()
      } catch {}
    }
  }

  async _readChunk(i) {
    const ch = this.manifest && Array.isArray(this.manifest.chunks) ? this.manifest.chunks[i] : null
    if (!ch || ch.i !== i || !Number.isSafeInteger(ch.n) || ch.n <= 0 || ch.n > MAX_CHUNK_BYTES) {
      throw new SdkError(ERR.PROTOCOL, `chunk ${i}: invalid size ${ch && ch.n}`)
    }
    let lastErr = null
    for (let attempt = 1; attempt <= this.maxAttempts; attempt += 1) {
      if (this.closed || this.rpc.closed) {
        throw lastErr || new SdkError(ERR.CLOSED, this.rpc.closed ? 'rpc client is closed' : 'chunk reader is closed')
      }
      try {
        return await this._readChunkOnce(i, ch)
      } catch (err) {
        lastErr = err
        if (this.closed || this.rpc.closed) break
        if (!isRetryableChunkError(err, this.rpc) || attempt >= this.maxAttempts) break
        await this._sleep(this.retryBaseMs * 2 ** (attempt - 1))
      }
    }
    throw lastErr || new SdkError(ERR.CLOSED, 'chunk reader is closed')
  }

  async read() {
    if (this.closed) throw new SdkError(ERR.CLOSED, 'chunk reader is closed')
    if (this.done || this.idx >= this.manifest.chunks.length) {
      this.done = true
      return null
    }
    const i = this.idx
    let cancelRead
    const cancelPromise = new Promise((_, reject) => {
      cancelRead = reject
    })
    this._cancelRead = cancelRead
    try {
      const buf = await Promise.race([this._readChunk(i), cancelPromise])
      if (this.closed) throw new SdkError(ERR.CLOSED, 'chunk reader is closed')
      this.idx += 1
      if (this.idx >= this.manifest.chunks.length) this.done = true
      return buf
    } catch (err) {
      if (this._cancelRead === cancelRead) this._cancelRead = null
      this.close()
      throw err
    } finally {
      if (this._cancelRead === cancelRead) this._cancelRead = null
    }
  }

  close() {
    if (this.closed) return
    this.closed = true
    const cancelRead = this._cancelRead
    this._cancelRead = null
    if (cancelRead) {
      try {
        cancelRead(new SdkError(ERR.CLOSED, 'chunk reader is closed'))
      } catch {}
    }
    const cancelTimeout = this._cancelTimeout
    this._cancelTimeout = null
    if (cancelTimeout) {
      try {
        cancelTimeout(new SdkError(ERR.CLOSED, 'chunk reader is closed'))
      } catch {}
    }
    const cancelSleep = this._cancelSleep
    this._cancelSleep = null
    if (cancelSleep) {
      try {
        cancelSleep()
      } catch {}
    }
    const body = this._curBody
    this._curBody = null
    if (body) {
      try {
        body.close()
      } catch {}
    }
  }
}

class Client {
  constructor({ invite, rpc, mux, conn, signaling, opts, emit, peerId }) {
    this.invite = invite
    this.rpc = rpc
    this.mux = mux
    this.conn = conn
    this.signaling = signaling
    this.peerId = peerId
    this._opts = opts || {}
    this._emit = emit
    this._snapshot = null
    this._closed = false
    this._abortErr = null
  }

  get node() {
    return this.rpc.node
  }

  get scope() {
    return this.rpc.scope
  }

  get closed() {
    return this._closed
  }

  hasCap(name) {
    return this.rpc.hasCap(name)
  }

  get supportsChunks() {
    return this.hasCap(CHUNK_CAP)
  }

  _ensureOpen() {
    if (this._closed) throw new SdkError(ERR.CLOSED, 'client is closed')
    if (this._abortErr) throw this._abortErr
  }

  _abort(err) {
    if (this._closed) return
    this._abortErr =
      err instanceof SdkError ? err : new SdkError(ERR.CLOSED, String((err && err.message) || err || 'connection closed'))
    try {
      this.rpc.close()
    } catch {}
    try {
      this.mux.close(this._abortErr)
    } catch {}
  }

  /** share() -> Promise<ShareSnapshot>{ version, collections:[{name, entries:[{path,sha,size}]}] } */
  async share() {
    this._ensureOpen()
    this._emit({ phase: 'share', nodeId: this.invite.nodeId })
    const snap = await this.rpc.shareGet()
    this._snapshot = snap
    this._emit({ phase: 'share', done: true, nodeId: this.invite.nodeId, version: snap.version, collections: snap.collections.length })
    return snap
  }

  async _resolve(path) {
    this._ensureOpen()
    if (!this._snapshot) await this.share()
    return findEntry(this._snapshot, path)
  }

  /**
   * 取文件内容 reader：节点广告 chunk.v1 且 off=0 时走 x.chunk.manifest + x.chunk.open
   * （逐块校验 sha256）；否则回退 blob.open（off 范围请求始终走 blob.open）。
   * 若节点声称支持但 x.chunk.manifest 返回 UNSUPPORTED，也回退 blob.open。
   */
  async _openBody(e, opts = {}) {
    const off = Number(opts.off) || 0
    if (off === 0 && this.supportsChunks) {
      let manifest = null
      try {
        manifest = await this.rpc.fetchChunkManifest(e.sha)
      } catch (err) {
        if (!err || err.code !== ERR.UNSUPPORTED) throw err
      }
      if (manifest) {
        if (manifest.size !== e.size) {
          throw new SdkError(ERR.PROTOCOL, `manifest size ${manifest.size} != entry size ${e.size}`)
        }
        const chunkOpts = {
          maxAttempts: this._opts.chunkMaxAttempts,
          retryBaseMs: this._opts.chunkRetryBaseMs,
          idleTimeoutMs: this._opts.chunkIdleTimeoutMs,
        }
        return { body: new ChunkBodyReader(this.rpc, manifest, chunkOpts), mode: 'chunk', manifest }
      }
    }
    const { body } = await this.rpc.blobOpen(e.sha, { off, n: 0 })
    return { body, mode: 'blob', manifest: null }
  }

  /** open(path, {off}) -> Promise<ReadableStream<Uint8Array>>（chunk.v1 分块读取；回退 blob.open） */
  async open(path, opts = {}) {
    const off = Number(opts.off) || 0
    const e = await this._resolve(path)
    if (off < 0 || off > e.size) throw new SdkError(ERR.RANGE, `open: off ${off} out of range (size ${e.size})`)
    const { body } = await this._openBody(e, { off })
    let finished = false
    const finish = () => {
      if (finished) return
      finished = true
      try {
        body.close()
      } catch {}
    }
    return new ReadableStream({
      async pull(controller) {
        try {
          const chunk = await body.read()
          if (chunk === null) {
            finish()
            controller.close()
          } else {
            controller.enqueue(chunk)
          }
        } catch (err) {
          finished = true
          try {
            body.close()
          } catch {}
          controller.error(err)
        }
      },
      cancel() {
        finish()
      },
    })
  }

  /** save(path, {name?, onProgress?}) -> Promise<{bytes, shaOk:true}>；sha/size 不符 reject ERR_SHA_MISMATCH。 */
  async save(path, opts = {}) {
    const e = await this._resolve(path)
    const fileName = opts.name || baseName(e.path)
    const meta = { path: `${e.collection}/${e.path}`, name: fileName, sha: e.sha, size: e.size }
    const onP = (q) => {
      if (typeof opts.onProgress === 'function') {
        try {
          opts.onProgress(q)
        } catch {}
      }
      this._emit(q)
    }
    const { body, mode, manifest } = await this._openBody(e, { off: 0 })
    const via = mode === 'chunk'
      ? { mode, chunkCount: manifest.chunkCount, chunkSize: manifest.chunkSize }
      : { mode }
    onP({ phase: 'download', ...meta, ...via, done: 0, total: e.size })
    try {
      const res = await saveStream({
        body,
        sha: e.sha,
        size: e.size,
        name: fileName,
        env: this._opts.env,
        onProgress: (q) => onP({ ...meta, ...via, ...q }),
      })
      onP({ phase: 'done', ...meta, ...via, done: res.bytes, total: e.size, shaOk: true })
      return { bytes: res.bytes, shaOk: true }
    } finally {
      try {
        body.close()
      } catch {}
    }
  }

  async ping() {
    this._ensureOpen()
    return this.rpc.ping()
  }

  close() {
    if (this._closed) return
    this._closed = true
    try {
      this.rpc.close()
    } catch {}
    try {
      this.mux.close(new SdkError(ERR.CLOSED, 'client closed'))
    } catch {}
    try {
      this.conn.close()
    } catch {}
    try {
      this.signaling.close()
    } catch {}
    this._emit({ phase: 'closed', nodeId: this.invite.nodeId })
  }
}