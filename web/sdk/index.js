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

/**
 * ChunkBodyReader：按 manifest 顺序逐块调用 x.chunk.open 的只读流。
 * 每块校验 header.sha/header.size 对齐 manifest，读完校验整块 sha256；任一块失败立即报错。
 * read() 返回 Uint8Array 片段，null 表示读完；close() 关闭当前流（幂等）。
 */
export class ChunkBodyReader {
  constructor(rpc, manifest) {
    this.rpc = rpc
    this.manifest = manifest
    this.idx = 0
    this.cur = null
    this.curBody = null
    this.curHash = null
    this.curDone = 0
    this.closed = false
    this.done = false
  }

  async _openChunk(i) {
    const ch = this.manifest.chunks[i]
    const { header, body } = await this.rpc.openChunk(this.manifest.fileSha, i)
    if (header.sha !== ch.sha || header.size !== ch.n) {
      try {
        body.close()
      } catch {}
      throw new SdkError(ERR.PROTOCOL, `chunk ${i}: header sha/size mismatch`)
    }
    this.cur = ch
    this.curBody = body
    this.curHash = new Sha256()
    this.curDone = 0
  }

  async read() {
    if (this.closed) throw new SdkError(ERR.CLOSED, 'chunk reader is closed')
    for (;;) {
      if (this.done || this.idx >= this.manifest.chunks.length) {
        this.done = true
        return null
      }
      if (!this.curBody) await this._openChunk(this.idx)
      let piece
      try {
        piece = await this.curBody.read()
      } catch (err) {
        this.close()
        throw err
      }
      if (piece !== null) {
        this.curHash.update(piece)
        this.curDone += piece.length
        return piece
      }
      const ch = this.cur
      const got = this.curHash.digestHex()
      try {
        this.curBody.close()
      } catch {}
      this.cur = null
      this.curBody = null
      this.curHash = null
      this.curDone = 0
      if (got !== ch.sha) {
        this.close()
        throw new SdkError(ERR.SHA_MISMATCH, `chunk ${this.idx} sha256 mismatch: got ${got}, want ${ch.sha}`)
      }
      this.idx += 1
      if (this.idx >= this.manifest.chunks.length) {
        this.done = true
        return null
      }
    }
  }

  close() {
    if (this.closed) return
    this.closed = true
    const body = this.curBody
    this.curBody = null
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
        return { body: new ChunkBodyReader(this.rpc, manifest), mode: 'chunk', manifest }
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