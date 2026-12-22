// rpc.js — drive 协议 v1 客户端（4 个方法：hello / share.get / blob.open / ping）。
// 一条 mux 流一个请求：首帧 = 4 字节大端长度 + UTF-8 JSON（与 core.WriteMsg 同格式）；
// 成功响应首帧 `{"ok":true,...平铺}`；错误 `{"ok":false,"code":"...","msg":"..."}`；
// blob.open 的首帧之后同一流直接跟 n 字节原始数据（无长度帧）。
import { SdkError, ERR } from './errors.js'
import { concatBytes, EMPTY_BYTES } from './mux.js'

export const PROTOCOL_VERSION = 1
export const MAX_MSG = 1 << 20 // core.MaxMsg
const BODY_CHUNK = 256 * 1024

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
    this.caps = Array.isArray(opts.caps) && opts.caps.length ? opts.caps.slice() : ['sha256', 'range']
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

  async shareGet() {
    const { result, stream } = await this._call('share.get', {})
    stream.end()
    const snap = result.snapshot
    if (!snap || typeof snap !== 'object' || !Array.isArray(snap.collections)) {
      throw new SdkError(ERR.PROTOCOL, 'share.get: missing snapshot.collections')
    }
    return snap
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