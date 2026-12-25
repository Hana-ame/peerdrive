// rpc.js — drive 协议 v1 客户端（核心 4 方法 hello / share.get / blob.open / ping + additive x.chunk.*）。
// 一条 mux 流一个请求：首帧 = 4 字节大端长度 + UTF-8 JSON（与 core.WriteMsg 同格式）；
// 成功响应首帧 `{"ok":true,...平铺}`；错误 `{"ok":false,"code":"...","msg":"..."}`；
// blob.open / x.chunk.open 的首帧之后同一流直接跟原始数据（无长度帧）。
import { SdkError, ERR } from './errors.js'
import { concatBytes, EMPTY_BYTES } from './mux.js'

export const PROTOCOL_VERSION = 1
export const CHUNK_CAP = 'chunk.v1'
export const SHARE_PAGE_CAP = 'share.page.v1'
export const SHARE_PAGE_DEFAULT = 512 // core.SharePageDefault
export const MAX_MSG = 1 << 20 // core.MaxMsg
const BODY_CHUNK = 256 * 1024
const SHA_RE = /^[0-9a-f]{64}$/

function isHash(v) {
  return typeof v === 'string' && SHA_RE.test(v)
}

function isSafeNat(v) {
  return Number.isSafeInteger(v) && v >= 0
}

/** encodeMsg(obj) -> Uint8Array：4 字节大端长度前缀 + UTF-8 JSON（= Go core.WriteMsg 字节）。 */
export function encodeMsg(obj) {
  const body = new TextEncoder().encode(JSON.stringify(obj))
  if (body.length === 0) throw new SdkError(ERR.PROTOCOL, 'empty message')
  if (body.length > MAX_MSG) throw new SdkError(ERR.PROTOCOL, `message too large: ${body.length} > ${MAX_MSG}`)
  const out = new Uint8Array(4 + body.length)
  new DataView(out.buffer).setUint32(0, body.length)
  out.set(body, 4)
  return out
}

/** ByteReader：在 MuxStream（块级 read()）上做定长 / 长度前缀读取。 */
export class ByteReader {
  constructor(stream) {
    this.stream = stream
    this.buf = EMPTY_BYTES
    this.ended = false
  }

  async _more() {
    if (this.ended) return false
    const chunk = await this.stream.read()
    if (chunk === null || chunk === undefined) {
      this.ended = true
      return false
    }
    if (chunk.length) this.buf = this.buf.length ? concatBytes(this.buf, chunk) : chunk
    return true
  }

  async readExact(n) {
    if (!Number.isInteger(n) || n < 0) throw new SdkError(ERR.PROTOCOL, `bad read length: ${n}`)
    while (this.buf.length < n) {
      if (!(await this._more())) throw new SdkError(ERR.TRUNCATED, `stream ended after ${this.buf.length}/${n} bytes`)
    }
    const out = this.buf.slice(0, n)
    this.buf = this.buf.length === n ? EMPTY_BYTES : this.buf.slice(n)
    return out
  }

  /** readSome(max) -> Uint8Array(1..max) | null(EOF)。 */
  async readSome(max) {
    while (this.buf.length === 0) {
      if (this.ended) return null
      const chunk = await this.stream.read()
      if (chunk === null || chunk === undefined) {
        this.ended = true
        return null
      }
      if (chunk.length) this.buf = chunk
    }
    if (this.buf.length > max) {
      const out = this.buf.slice(0, max)
      this.buf = this.buf.slice(max)
      return out
    }
    const out = this.buf
    this.buf = EMPTY_BYTES
    return out
  }

  /** readMsg() -> 解析一帧 4 字节长度前缀 + JSON。 */
  async readMsg() {
    const hdr = await this.readExact(4)
    const len = new DataView(hdr.buffer, hdr.byteOffset, 4).getUint32(0)
    if (len === 0) throw new SdkError(ERR.PROTOCOL, 'empty frame')
    if (len > MAX_MSG) throw new SdkError(ERR.PROTOCOL, `frame too large: ${len} > ${MAX_MSG}`)
    const body = await this.readExact(len)
    let obj
    try {
      obj = JSON.parse(new TextDecoder().decode(body))
    } catch (e) {
      throw new SdkError(ERR.PROTOCOL, 'bad json frame: ' + ((e && e.message) || e))
    }
    if (!obj || typeof obj !== 'object' || Array.isArray(obj)) throw new SdkError(ERR.PROTOCOL, 'frame is not an object')
    return obj
  }
}

/** BlobBodyReader：blob.open 首帧之后的 n 字节原始数据；read() 至多返回一块，null = 读完。 */
export class BlobBodyReader {
  constructor(reader, stream, remain) {
    this.reader = reader
    this.stream = stream
    this.remain = remain
    this.closed = false
  }

  async read() {
    if (this.remain <= 0) return null
    const chunk = await this.reader.readSome(Math.min(this.remain, BODY_CHUNK))
    if (chunk === null) throw new SdkError(ERR.TRUNCATED, `blob stream ended with ${this.remain} bytes missing`)
    this.remain -= chunk.length
    return chunk
  }

  close() {
    if (this.closed) return
    this.closed = true
    try {
      this.stream.end()
    } catch {}
  }
}

/** RpcClient：复用一条 Mux；每次调用 openStream() 开一条新流。 */
export class RpcClient {
  constructor(mux, opts = {}) {
    if (!mux) throw new TypeError('RpcClient: mux required')
    this.mux = mux
    this.token = opts.token || ''
    this.caps = Array.isArray(opts.caps) && opts.caps.length ? opts.caps.slice() : ['sha256', 'range', CHUNK_CAP]
    this.seq = 0
    this.node = null
    this.scope = ''
    this.closed = false
  }

  _nextId() {
    this.seq = (this.seq + 1) >>> 0
    if (this.seq === 0) this.seq = 1
    return this.seq
  }

  async _call(m, p) {
    if (this.closed) throw new SdkError(ERR.CLOSED, 'rpc client is closed')
    const st = this.mux.openStream()
    try {
      const req = { v: PROTOCOL_VERSION, m, id: this._nextId() }
      if (p !== undefined) req.p = p
      await st.write(encodeMsg(req))
      const reader = new ByteReader(st)
      const head = await reader.readMsg()
      if (head.ok !== true) {
        throw new SdkError(head.code || ERR.INTERNAL, head.msg || `${m} failed`, { method: m })
      }
      return { result: head, reader, stream: st }
    } catch (e) {
      st.reset(e instanceof SdkError ? e : undefined)
      throw e
    }
  }

  async hello() {
    const p = { v: PROTOCOL_VERSION, caps: this.caps }
    if (this.token) p.token = this.token
    const { result, stream } = await this._call('hello', p)
    const node = result.node
    if (!node || typeof node !== 'object' || typeof node.nodeId !== 'string') {
      stream.end()
      throw new SdkError(ERR.PROTOCOL, 'hello: response missing node.nodeId')
    }
    this.node = {
      nodeId: node.nodeId,
      proto: typeof node.proto === 'string' ? node.proto : '',
      caps: Array.isArray(node.caps) ? node.caps.slice() : [],
    }
    this.scope = typeof result.scope === 'string' ? result.scope : ''
    stream.end()
    return { node: this.node, scope: this.scope }
  }

  /** share.get 单页：{after?, limit?} → {snapshot, next}；零值参数（{}）= 整份快照（v1 兼容）。 */
  async shareGetPage(p) {
    const { result, stream } = await this._call('share.get', p)
    stream.end()
    const snap = result.snapshot
    if (!snap || typeof snap !== 'object' || !Array.isArray(snap.collections)) {
      throw new SdkError(ERR.PROTOCOL, 'share.get: missing snapshot.collections')
    }
    return { snapshot: snap, next: typeof result.next === 'string' ? result.next : '' }
  }

  /**
   * share.get：返回当前 scope 的完整 ShareSnapshot。
   * 对端声明 share.page.v1 时按游标自动分页并合并（单页受 1 MiB 帧上限约束，大清单不会整帧超限）；
   * 页间 version 变化（对端清单刚被修改）整体重拉，最多 3 次。旧服务端（无该 cap）走整份回包 p={}。
   */
  async shareGet() {
    if (!this.hasCap(SHARE_PAGE_CAP)) {
      const { snapshot } = await this.shareGetPage({})
      return snapshot
    }
    for (let attempt = 0; attempt < 3; attempt += 1) {
      const merged = await this._shareGetAll()
      if (merged) return merged
    }
    throw new SdkError(ERR.PROTOCOL, 'share.get: snapshot changed during pagination')
  }

  /** 拉完所有页并按合集名合并（跨页的合集拼接 entries）；页间 version 不一致返回 null（调用方重拉）。 */
  async _shareGetAll() {
    const collections = []
    const byName = new Map()
    let version = null
    let after = ''
    for (;;) {
      const p = after ? { after, limit: SHARE_PAGE_DEFAULT } : { limit: SHARE_PAGE_DEFAULT }
      const { snapshot, next } = await this.shareGetPage(p)
      if (version === null) version = snapshot.version
      else if (snapshot.version !== version) return null
      for (const col of snapshot.collections) {
        if (!col || typeof col !== 'object' || typeof col.name !== 'string' || !Array.isArray(col.entries)) {
          throw new SdkError(ERR.PROTOCOL, 'share.get: bad collection in page')
        }
        let idx = byName.get(col.name)
        if (idx === undefined) {
          idx = collections.length
          byName.set(col.name, idx)
          collections.push({ ...col, entries: [] })
        }
        collections[idx].entries.push(...col.entries)
      }
      if (!next) return { version, collections }
      if (next === after) throw new SdkError(ERR.PROTOCOL, 'share.get: pagination did not advance')
      after = next
    }
  }

  async blobOpen(sha, opts = {}) {
    const off = Number(opts.off) || 0
    const n = Number(opts.n) || 0
    const { result, reader, stream } = await this._call('blob.open', { sha, off, n })
    const header = {
      sha: result.sha,
      size: Number(result.size) || 0,
      off: Number(result.off) || 0,
      n: Number(result.n) || 0,
    }
    if (typeof header.sha !== 'string') {
      stream.end()
      throw new SdkError(ERR.PROTOCOL, 'blob.open: response missing sha')
    }
    if (header.n < 0) {
      stream.end()
      throw new SdkError(ERR.PROTOCOL, `blob.open: negative n ${header.n}`)
    }
    return { header, body: new BlobBodyReader(reader, stream, header.n) }
  }

  hasCap(name) {
    return !!(this.node && Array.isArray(this.node.caps) && this.node.caps.includes(name))
  }

  /**
   * x.chunk.manifest 单页：{fileSha, after?, limit?} -> {fileSha,size,chunkSize,chunkCount,chunks,next}。
   * chunk 元素归一化为 {i, off, n, sha}（wire 字段名 i/off/n/sha）。
   */
  async chunkManifest(fileSha, opts = {}) {
    if (!isHash(fileSha)) throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: invalid fileSha')
    const after = opts.after === undefined ? 0 : Number(opts.after)
    const limit = opts.limit === undefined ? 0 : Number(opts.limit)
    if (!isSafeNat(after) || !isSafeNat(limit)) {
      throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: after/limit must be non-negative integers')
    }
    const p = { fileSha }
    if (after) p.after = after
    if (limit) p.limit = limit
    const { result, stream } = await this._call('x.chunk.manifest', p)
    stream.end()
    if (result.fileSha !== fileSha) throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: response fileSha mismatch')
    if (!isSafeNat(result.size) || !isSafeNat(result.chunkSize) || result.chunkSize === 0 || !isSafeNat(result.chunkCount) || !isSafeNat(result.next)) {
      throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: bad metadata')
    }
    if (!Array.isArray(result.chunks)) throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: missing chunks')
    const chunks = result.chunks.map((raw, k) => {
      if (!raw || typeof raw !== 'object' || !isSafeNat(raw.i) || !isSafeNat(raw.off) || !isSafeNat(raw.n) || raw.n === 0 || !isHash(raw.sha)) {
        throw new SdkError(ERR.PROTOCOL, `x.chunk.manifest: bad chunk at page offset ${k}`)
      }
      if (raw.i !== after + k) throw new SdkError(ERR.PROTOCOL, `x.chunk.manifest: chunk index ${raw.i} out of sequence (want ${after + k})`)
      if (raw.off + raw.n > result.size) throw new SdkError(ERR.PROTOCOL, `x.chunk.manifest: chunk ${raw.i} exceeds file size`)
      return { i: raw.i, off: raw.off, n: raw.n, sha: raw.sha }
    })
    if (result.next > result.chunkCount) throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: next exceeds chunkCount')
    if (chunks.length > 0 && result.next !== after + chunks.length) {
      throw new SdkError(ERR.PROTOCOL, `x.chunk.manifest: next ${result.next} does not advance by ${chunks.length}`)
    }
    return {
      fileSha: result.fileSha,
      size: result.size,
      chunkSize: result.chunkSize,
      chunkCount: result.chunkCount,
      chunks,
      next: result.next,
    }
  }

  /** 拉取完整 manifest（自动分页 + 校验元数据一致、索引连续、总大小一致）。 */
  async fetchChunkManifest(fileSha) {
    let page = await this.chunkManifest(fileSha, { after: 0 })
    const meta = {
      fileSha: page.fileSha,
      size: page.size,
      chunkSize: page.chunkSize,
      chunkCount: page.chunkCount,
    }
    if (meta.chunkCount === 0 && meta.size !== 0) {
      throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: empty manifest with non-zero size')
    }
    const chunks = []
    let after = 0
    for (;;) {
      if (
        page.fileSha !== meta.fileSha ||
        page.size !== meta.size ||
        page.chunkSize !== meta.chunkSize ||
        page.chunkCount !== meta.chunkCount
      ) {
        throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: page metadata changed during pagination')
      }
      chunks.push(...page.chunks)
      if (chunks.length > meta.chunkCount) throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: too many chunks')
      if (page.next === meta.chunkCount) break
      if (page.next <= after) throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: pagination did not advance')
      after = page.next
      page = await this.chunkManifest(fileSha, { after })
    }
    if (chunks.length !== meta.chunkCount) throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: chunk count mismatch')
    let off = 0
    for (let i = 0; i < chunks.length; i += 1) {
      const ch = chunks[i]
      if (ch.i !== i || ch.off !== off || ch.n <= 0 || ch.n > meta.chunkSize) {
        throw new SdkError(ERR.PROTOCOL, `x.chunk.manifest: chunk ${i} layout mismatch`)
      }
      off += ch.n
    }
    if (off !== meta.size) throw new SdkError(ERR.PROTOCOL, 'x.chunk.manifest: chunks do not cover file size')
    return { ...meta, chunks }
  }

  /** x.chunk.open：{fileSha, idx} -> {header:{fileSha,idx,sha,size}, body}；调用方按 manifest.chunks[idx].sha / n 校验。 */
  async openChunk(fileSha, idx) {
    if (!isHash(fileSha)) throw new SdkError(ERR.PROTOCOL, 'x.chunk.open: invalid fileSha')
    if (!isSafeNat(idx)) throw new SdkError(ERR.PROTOCOL, 'x.chunk.open: invalid chunk index')
    const { result, reader, stream } = await this._call('x.chunk.open', { fileSha, idx })
    const header = {
      fileSha: result.fileSha,
      idx: result.idx,
      sha: result.sha,
      size: result.size,
    }
    if (header.fileSha !== fileSha || header.idx !== idx || !isHash(header.sha) || !isSafeNat(header.size)) {
      stream.end()
      throw new SdkError(ERR.PROTOCOL, 'x.chunk.open: bad response header')
    }
    return { header, body: new BlobBodyReader(reader, stream, header.size) }
  }

  async ping() {
    const t0 = Date.now()
    const { stream } = await this._call('ping', {})
    stream.end()
    return Date.now() - t0
  }

  close() {
    this.closed = true
  }
}