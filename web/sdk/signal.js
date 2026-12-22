// signal.js — PeerJS-compatible signaling WebSocket subset (OPEN / OFFER / ANSWER / CANDIDATE / HEARTBEAT / LEAVE / ERROR).
// 我们不用 PeerJS 库，只走它的信令协议（与 net/peerjs.go 的 buildPeerJSURL / pjMessage 对齐）。
import { SdkError, ERR } from './errors.js'

export const PEERJS_KEY = 'peerjs'
export const PEERJS_VERSION = '1.5.2'

function payloadText(p) {
  if (p == null) return ''
  return typeof p === 'string' ? p : JSON.stringify(p)
}

/** buildSignalUrl(signal, {id, token}) -> ws(s)://<host>/peerjs?key=peerjs&id=&token=&version=1.5.2 */
export function buildSignalUrl(signal, opts = {}) {
  let b = String(signal || '').trim().replace(/\/+$/, '')
  if (!b) throw new SdkError(ERR.NO_SIGNAL, 'empty signaling address')
  if (b.startsWith('https://')) b = 'wss://' + b.slice('https://'.length)
  else if (b.startsWith('http://')) b = 'ws://' + b.slice('http://'.length)
  else if (!b.startsWith('ws://') && !b.startsWith('wss://')) {
    if (b.includes('://')) throw new SdkError(ERR.INVITE, 'unsupported signaling scheme: ' + b)
    b = 'wss://' + b
  }
  if (!/\/peerjs$/.test(b)) b += '/peerjs'
  const qs = [
    'key=' + encodeURIComponent(opts.key || PEERJS_KEY),
    'id=' + encodeURIComponent(opts.id || ''),
    'token=' + encodeURIComponent(opts.token || ''),
    'version=' + encodeURIComponent(opts.version || PEERJS_VERSION),
  ].join('&')
  return b + (b.includes('?') ? '&' : '?') + qs
}

/**
 * Signaling：connect() 等到服务端 OPEN 才 resolve；之后按 HEARTBEAT 间隔发 {type:"HEARTBEAT"}。
 * onSignal(type, src, payload) 收到 OFFER/ANSWER/CANDIDATE/LEAVE；onClose(err) 连接关闭时回调。
 */
export class Signaling {
  constructor(url, opts = {}) {
    this.url = url
    const Impl = opts.WebSocketImpl || globalThis.WebSocket
    if (typeof Impl !== 'function') throw new SdkError(ERR.NO_WS, 'WebSocket is not available in this environment')
    this._Impl = Impl
    this.heartbeatMs = opts.heartbeatMs || 5000
    this.openTimeoutMs = opts.openTimeoutMs || 15000
    this.onSignal = opts.onSignal || null
    this.onClose = opts.onClose || null
    this.onError = opts.onError || null
    this.ws = null
    this.closed = false
    this._hbTimer = null
  }

  connect() {
    return new Promise((resolve, reject) => {
      let ws
      try {
        ws = new this._Impl(this.url)
      } catch (e) {
        reject(new SdkError(ERR.CONNECT, 'cannot open signaling websocket: ' + ((e && e.message) || e)))
        return
      }
      this.ws = ws
      try {
        ws.binaryType = 'arraybuffer'
      } catch {}
      let settled = false
      const timer = setTimeout(() => {
        if (settled) return
        settled = true
        this._shutdown()
        reject(new SdkError(ERR.TIMEOUT, `signaling OPEN timeout after ${this.openTimeoutMs}ms`))
      }, this.openTimeoutMs)
      const settle = (err) => {
        if (settled) return
        settled = true
        clearTimeout(timer)
        if (err) reject(err)
        else resolve(this)
      }
      ws.onmessage = (ev) => {
        let m
        try {
          m = JSON.parse(typeof ev.data === 'string' ? ev.data : new TextDecoder().decode(ev.data))
        } catch {
          return
        }
        if (!m || typeof m.type !== 'string') return
        if (!settled) {
          if (m.type === 'OPEN') {
            settle(null)
            this._startHeartbeat()
          } else if (m.type === 'ERROR' || m.type === 'ID-TAKEN') {
            settle(new SdkError(ERR.SIGNAL, `${m.type}: ${payloadText(m.payload)}`))
            this._shutdown()
          }
          return
        }
        this._dispatch(m)
      }
      ws.onerror = () => {
        if (!settled) settle(new SdkError(ERR.CONNECT, 'signaling websocket error'))
      }
      ws.onclose = () => {
        if (!settled) {
          settle(new SdkError(ERR.CONNECT, 'signaling closed before OPEN'))
          return
        }
        this._handleClose(null)
      }
    })
  }

  _dispatch(m) {
    switch (m.type) {
      case 'OFFER':
      case 'ANSWER':
      case 'CANDIDATE':
      case 'LEAVE': {
        const sig = m.payload && typeof m.payload === 'object' ? m.payload : {}
        if (typeof this.onSignal === 'function') {
          try {
            this.onSignal(m.type, m.src || '', sig)
          } catch (e) {
            if (typeof this.onError === 'function') this.onError(e)
          }
        }
        return
      }
      case 'ERROR':
        if (typeof this.onError === 'function') this.onError(new SdkError(ERR.SIGNAL, payloadText(m.payload)))
        return
      default:
        return // HEARTBEAT acks etc.
    }
  }

  /** send(type, dst, payload) -> boolean（ws 未 OPEN 时返回 false，不抛）。 */
  send(type, dst, payload) {
    const ws = this.ws
    if (this.closed || !ws || ws.readyState !== 1) return false
    const m = { type }
    if (dst) m.dst = dst
    if (payload !== undefined) m.payload = payload
    try {
      ws.send(JSON.stringify(m))
      return true
    } catch {
      return false
    }
  }

  _startHeartbeat() {
    if (this._hbTimer) return
    this._hbTimer = setInterval(() => {
      this.send('HEARTBEAT', '', undefined)
    }, this.heartbeatMs)
    // Node：别让心跳定时器拖住进程退出（浏览器里 setInterval 返回数字，没有 unref）。
    if (this._hbTimer && typeof this._hbTimer.unref === 'function') this._hbTimer.unref()
  }

  _handleClose(err) {
    if (this.closed) return
    this.closed = true
    if (this._hbTimer) {
      clearInterval(this._hbTimer)
      this._hbTimer = null
    }
    if (typeof this.onClose === 'function') {
      try {
        this.onClose(err)
      } catch {}
    }
  }

  _shutdown() {
    this.closed = true
    if (this._hbTimer) {
      clearInterval(this._hbTimer)
      this._hbTimer = null
    }
    const ws = this.ws
    if (ws) {
      try {
        ws.close()
      } catch {}
    }
  }

  close() {
    this._shutdown()
  }
}