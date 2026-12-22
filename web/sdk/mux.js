// mux.js — 9-byte frame multiplexer carried over one ordered DataChannel.
// 与 net/mux.go（p2ptun bridge.go 同格式）字节级一致：
//   [type:1][streamID:4 BE][len:4 BE][payload:len]
// frame type 数值冻结为 p2ptun bridge.go 的常量（net/mux.go 照抄它们）：
//   OPEN=1 (frameSyn) · DATA=2 (frameData) · CLOSE=3 (frameFin) · PING=4 (framePing) · PONG=5 (framePong) · RST=6 (frameRst)
import { SdkError, ERR } from './errors.js'

export const FRAME = Object.freeze({ OPEN: 1, DATA: 2, CLOSE: 3, PING: 4, PONG: 5, RST: 6 })
export const FRAME_HEADER_SIZE = 9
export const MAX_CHUNK = 32 * 1024 // 与 p2ptun maxChunkSize 一致：单帧 payload 上限（发送侧按它切块）
const MAX_FRAME_PAYLOAD = 64 * 1024 * 1024
export const EMPTY_BYTES = new Uint8Array(0)

export function asBytes(data) {
  if (data instanceof Uint8Array) return data
  if (typeof ArrayBuffer !== 'undefined' && data instanceof ArrayBuffer) return new Uint8Array(data)
  if (typeof ArrayBuffer !== 'undefined' && ArrayBuffer.isView(data)) {
    return new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
  }
  throw new TypeError('mux: expected bytes')
}

export function concatBytes(a, b) {
  if (!a.length) return b
  if (!b.length) return a
  const out = new Uint8Array(a.length + b.length)
  out.set(a, 0)
  out.set(b, a.length)
  return out
}

/** encodeFrame(type, id, payload) -> Uint8Array（9 字节头 + payload）。 */
export function encodeFrame(type, id, payload) {
  const body = payload ? asBytes(payload) : EMPTY_BYTES
  const out = new Uint8Array(FRAME_HEADER_SIZE + body.length)
  const dv = new DataView(out.buffer)
  out[0] = type & 0xff
  dv.setUint32(1, id >>> 0)
  dv.setUint32(5, body.length >>> 0)
  if (body.length) out.set(body, FRAME_HEADER_SIZE)
  return out
}

/** FrameDecoder: 字节流 → 帧序列。允许一帧跨多个 DataChannel 消息，也允许一条消息里粘多帧。 */
export class FrameDecoder {
  constructor() {
    this._buf = EMPTY_BYTES
  }

  push(chunk) {
    const bytes = asBytes(chunk)
    if (bytes.length) this._buf = concatBytes(this._buf, bytes)
    const frames = []
    const buf = this._buf
    let off = 0
    while (buf.length - off >= FRAME_HEADER_SIZE) {
      const dv = new DataView(buf.buffer, buf.byteOffset + off, FRAME_HEADER_SIZE)
      const type = buf[off]
      const id = dv.getUint32(1)
      const len = dv.getUint32(5)
      if (len > MAX_FRAME_PAYLOAD) throw new SdkError(ERR.PROTOCOL, `mux frame too large: ${len}`)
      if (buf.length - off < FRAME_HEADER_SIZE + len) break
      const start = off + FRAME_HEADER_SIZE
      frames.push({ type, id, payload: buf.slice(start, start + len) })
      off = start + len
    }
    if (off === buf.length) this._buf = EMPTY_BYTES
    else if (off > 0) this._buf = buf.slice(off)
    return frames
  }

  get pending() {
    return this._buf.length
  }
}

/** MuxStream: 一条虚拟流。read() → 下一块字节（Promise<Uint8Array|null>，null=对端 FIN）；write(bytes) 按 MAX_CHUNK 切 DATA 帧；end() 发 FIN。 */
export class MuxStream {
  constructor(mux, id) {
    this.mux = mux
    this.id = id
    this._chunks = []
    this._waiter = null
    this._eof = false // remote sent CLOSE
    this._err = null // reset / mux closed
    this._ended = false // local sent CLOSE/RST
  }

  _push(payload) {
    if (this._eof || this._err) return
    if (this._waiter) {
      const w = this._waiter
      this._waiter = null
      w.resolve(payload)
    } else {
      this._chunks.push(payload)
    }
  }

  _end(err) {
    if (this._eof || this._err) return
    if (err) this._err = err
    else this._eof = true
    if (this._waiter) {
      const w = this._waiter
      this._waiter = null
      if (err) w.reject(err)
      else w.resolve(null)
    }
  }

  read() {
    if (this._chunks.length) return Promise.resolve(this._chunks.shift())
    if (this._err) {
      const e = this._err
      this._err = null
      return Promise.reject(e)
    }
    if (this._eof) return Promise.resolve(null)
    return new Promise((resolve, reject) => {
      this._waiter = { resolve, reject }
    })
  }

  async write(data) {
    if (this._ended) throw new SdkError(ERR.CLOSED, 'stream is closed')
    const bytes = asBytes(data)
    for (let off = 0; off < bytes.length; off += MAX_CHUNK) {
      await this.mux._sendFrame(FRAME.DATA, this.id, bytes.subarray(off, Math.min(off + MAX_CHUNK, bytes.length)))
    }
  }

  end() {
    if (this._ended) return Promise.resolve()
    // 半关闭：收到对端 CLOSE（_eof）只说明「对端不再发」，本端方向的 CLOSE 仍要发（对端可能在等本端结束）。
    this._ended = true
    if (this.mux._closed) return Promise.resolve()
    return this.mux._sendFrame(FRAME.CLOSE, this.id, EMPTY_BYTES).catch(() => {})
  }

  reset(reason) {
    if (this._ended) return Promise.resolve()
    this._ended = true
    if (this._eof || this.mux._closed) return Promise.resolve()
    this._end(reason || new SdkError(ERR.RESET, 'stream reset'))
    return this.mux._sendFrame(FRAME.RST, this.id, EMPTY_BYTES).catch(() => {})
  }

  close() {
    return this.end()
  }
}

/**
 * Mux: 绑定一条 send(bytes)（通常 = DataChannel.send）。
 * inbound 字节交给 handleData(buf)；openStream() 分配 streamID（从 1 起）并发 OPEN 帧。
 * 发送经 promise 链串行化，保证 OPEN 先于同流的 DATA，且不受背压等待乱序。
 */
export class Mux {
  constructor(opts = {}) {
    if (typeof opts.send !== 'function') throw new TypeError('Mux: opts.send must be a function')
    this._send = opts.send
    this._onStream = opts.onStream || null
    this._decoder = new FrameDecoder()
    this._streams = new Map()
    this._nextId = 0
    this._closed = false
    this._sendChain = Promise.resolve()
    this.onPong = null
  }

  get closed() {
    return this._closed
  }

  _allocId() {
    for (let i = 0; i < 0xffffffff; i++) {
      this._nextId = this._nextId >= 0xffffffff ? 1 : this._nextId + 1
      if (!this._streams.has(this._nextId)) return this._nextId
    }
    throw new SdkError(ERR.PROTOCOL, 'no free stream id')
  }

  _sendFrame(type, id, payload) {
    if (this._closed) return Promise.reject(new SdkError(ERR.CLOSED, 'mux is closed'))
    const frame = encodeFrame(type, id, payload)
    const p = this._sendChain.then(() => {
      if (this._closed) throw new SdkError(ERR.CLOSED, 'mux is closed')
      return this._send(frame)
    })
    this._sendChain = p.catch(() => {})
    return p
  }

  openStream() {
    if (this._closed) throw new SdkError(ERR.CLOSED, 'mux is closed')
    const id = this._allocId()
    const st = new MuxStream(this, id)
    this._streams.set(id, st)
    this._sendFrame(FRAME.OPEN, id, EMPTY_BYTES).catch(() => {})
    return st
  }

  handleData(data) {
    for (const f of this._decoder.push(data)) this._dispatch(f)
  }

  _dispatch(f) {
    const { type, id, payload } = f
    switch (type) {
      case FRAME.PING:
        if (!this._closed) this._sendFrame(FRAME.PONG, id, payload).catch(() => {})
        return
      case FRAME.PONG:
        if (typeof this.onPong === 'function') this.onPong(payload)
        return
      case FRAME.OPEN: {
        let st = this._streams.get(id)
        if (!st) {
          st = new MuxStream(this, id)
          this._streams.set(id, st)
        }
        if (typeof this._onStream === 'function') this._onStream(st)
        return
      }
      case FRAME.DATA: {
        const st = this._streams.get(id)
        if (st) st._push(payload)
        return
      }
      case FRAME.CLOSE: {
        const st = this._streams.get(id)
        if (st) {
          st._end()
          this._streams.delete(id)
        }
        return
      }
      case FRAME.RST: {
        const st = this._streams.get(id)
        if (st) {
          st._end(new SdkError(ERR.RESET, 'peer reset stream'))
          this._streams.delete(id)
        }
        return
      }
      default:
        return // unknown frame types are ignored (forward compatible)
    }
  }

  close(reason) {
    if (this._closed) return
    this._closed = true
    const err = reason || new SdkError(ERR.CLOSED, 'mux closed')
    for (const st of this._streams.values()) st._end(err)
    this._streams.clear()
  }
}