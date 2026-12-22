// rtc.js — browser is the offerer: RTCPeerConnection + createDataChannel('ctl', {ordered:true}) → OFFER → ANSWER → DC open → ctl init handshake（ctlHandshake）。
// 信令 payload 与 net/peerjs.go 的 pjSignal 对齐：
//   OFFER/ANSWER: {type:"data", connectionId, label, metadata, reliable, serialization, sdp:{type,sdp}}
//   CANDIDATE:    {type:"data", connectionId, candidate:{candidate,sdpMid,sdpMLineIndex,usernameFragment}}
// 我们只接受来自 pin 在 invite 里的 nodeId（src）与本次 connectionId 的信令。
import { SdkError, ERR } from './errors.js'

export const CTL_LABEL = 'ctl'
export const CTL_INIT = Object.freeze({ type: 'init', proto: 'classic' })
export const OFFER_METADATA = 'p2pd/1;proto=classic'
export const DEFAULT_ICE_SERVERS = Object.freeze([
  { urls: 'stun:stun.l.google.com:19302' },
  { urls: 'stun:stun1.l.google.com:19302' },
])

export function randomId(bytes = 8) {
  const b = new Uint8Array(bytes)
  const c = globalThis.crypto
  if (c && typeof c.getRandomValues === 'function') c.getRandomValues(b)
  else for (let i = 0; i < bytes; i++) b[i] = Math.floor(Math.random() * 256)
  let s = ''
  for (let i = 0; i < b.length; i++) s += b[i].toString(16).padStart(2, '0')
  return s
}

/**
 * establish({ signaling, nodeId, iceServers?, timeoutMs?, RTCPeerConnectionImpl?, connectionId?, metadata?, label? })
 *   -> Promise<{ pc, dc, connectionId, label, close() }>（DC open 时 resolve；失败/超时 reject ERR.CONNECT）。
 */
export function establish(opts = {}) {
  return new Promise((resolve, reject) => {
    const PC = opts.RTCPeerConnectionImpl || globalThis.RTCPeerConnection
    if (typeof PC !== 'function') {
      reject(new SdkError(ERR.NO_RTC, 'RTCPeerConnection is not available'))
      return
    }
    const signaling = opts.signaling
    if (!signaling || typeof signaling.send !== 'function') {
      reject(new SdkError(ERR.CONNECT, 'establish: signaling is required'))
      return
    }
    const timeoutMs = Number(opts.timeoutMs) || 15000
    const connectionId = opts.connectionId || randomId(8)
    const metadata = opts.metadata || OFFER_METADATA
    const label = opts.label || CTL_LABEL

    let pc = null
    let dc = null
    let done = false
    let remoteState = 'none' // none | setting | ready
    const pendingCands = []
    const timer = setTimeout(() => finish(new SdkError(ERR.CONNECT, `webrtc connect timeout after ${timeoutMs}ms`)), timeoutMs)

    function finish(err, value) {
      if (done) return
      done = true
      clearTimeout(timer)
      if (err) {
        try {
          if (pc && typeof pc.close === 'function') pc.close()
        } catch {}
        reject(err)
        return
      }
      resolve(value)
    }

    const closeAll = () => {
      try {
        if (dc && typeof dc.close === 'function') dc.close()
      } catch {}
      try {
        if (pc && typeof pc.close === 'function') pc.close()
      } catch {}
    }

    try {
      pc = new PC({ iceServers: opts.iceServers || DEFAULT_ICE_SERVERS })
      dc = pc.createDataChannel(label, { ordered: true })
    } catch (e) {
      finish(new SdkError(ERR.CONNECT, 'createDataChannel failed: ' + ((e && e.message) || e)))
      return
    }
    try {
      dc.binaryType = 'arraybuffer'
    } catch {}

    dc.onopen = () => {
      if (done) return
      finish(null, { pc, dc, connectionId, label, close: closeAll })
    }

    pc.onicecandidate = (ev) => {
      if (done) return
      const c = ev && ev.candidate
      if (!c) return
      const init = typeof c.toJSON === 'function' ? c.toJSON() : c
      if (!init || !init.candidate) return
      const cand = {
        candidate: init.candidate,
        sdpMid: init.sdpMid == null ? null : init.sdpMid,
        sdpMLineIndex: init.sdpMLineIndex == null ? null : init.sdpMLineIndex,
      }
      if (init.usernameFragment != null) cand.usernameFragment = init.usernameFragment
      signaling.send('CANDIDATE', opts.nodeId, { type: 'data', connectionId, candidate: cand })
    }

    pc.onconnectionstatechange = () => {
      const st = pc.connectionState
      if (!done && (st === 'failed' || st === 'closed')) finish(new SdkError(ERR.CONNECT, `webrtc connection ${st}`))
    }

    const onSignal = (type, src, sig) => {
      if (src && opts.nodeId && src !== opts.nodeId) return // pin: 只信 invite 里的 nodeID
      if (sig && sig.connectionId && sig.connectionId !== connectionId) return
      if (type === 'LEAVE') {
        if (!done) finish(new SdkError(ERR.CONNECT, 'peer sent LEAVE'))
        return
      }
      if (done) return
      if (type === 'ANSWER') {
        if (remoteState !== 'none') return
        const sdp = sig && sig.sdp && sig.sdp.sdp
        if (!sdp) return
        remoteState = 'setting'
        Promise.resolve(pc.setRemoteDescription({ type: 'answer', sdp }))
          .then(() => {
            remoteState = 'ready'
            const queued = pendingCands.splice(0)
            for (const cand of queued) Promise.resolve(pc.addIceCandidate(cand)).catch(() => {})
          })
          .catch((e) => {
            remoteState = 'none'
            finish(new SdkError(ERR.CONNECT, 'setRemoteDescription failed: ' + ((e && e.message) || e)))
          })
      } else if (type === 'CANDIDATE') {
        const c = sig && sig.candidate
        if (!c || !c.candidate) return
        const init = {
          candidate: c.candidate,
          sdpMid: c.sdpMid == null ? null : c.sdpMid,
          sdpMLineIndex: c.sdpMLineIndex == null ? null : c.sdpMLineIndex,
        }
        if (c.usernameFragment != null) init.usernameFragment = c.usernameFragment
        if (remoteState !== 'ready') {
          pendingCands.push(init)
          return
        }
        Promise.resolve(pc.addIceCandidate(init)).catch(() => {})
      }
    }
    signaling.onSignal = onSignal

    Promise.resolve()
      .then(async () => {
        const offer = await pc.createOffer()
        await pc.setLocalDescription(offer)
        const sdp = (pc.localDescription && pc.localDescription.sdp) || offer.sdp
        const sent = signaling.send('OFFER', opts.nodeId, {
          type: 'data',
          connectionId,
          label,
          metadata,
          reliable: true,
          serialization: 'binary',
          sdp: { type: 'offer', sdp },
        })
        if (sent === false) throw new SdkError(ERR.CONNECT, 'signaling is not open; cannot send OFFER')
      })
      .catch((e) => {
        finish(e instanceof SdkError ? e : new SdkError(ERR.CONNECT, 'createOffer failed: ' + ((e && e.message) || e)))
      })
  })
}

// decodeCtl 把 DataChannel 的一条控制消息解成文本（浏览器 binaryType=arraybuffer，测试也可能给 string）。
function decodeCtl(data) {
  if (typeof data === 'string') return data
  if (typeof ArrayBuffer !== 'undefined') {
    if (data instanceof ArrayBuffer) return new TextDecoder().decode(new Uint8Array(data))
    if (ArrayBuffer.isView(data)) return new TextDecoder().decode(new Uint8Array(data.buffer, data.byteOffset, data.byteLength))
  }
  throw new Error('unsupported ctl message payload')
}

/**
 * ctlHandshake(dc, {timeoutMs}) -> Promise<void>
 * 与 Go 侧 net/link.go handshakeListener / handshakeDialer 的 classic 握手对齐：
 *   browser 先发 {"type":"init","proto":"classic"}（UTF-8 JSON），等节点回同形 init 后，
 *   才可以把同一个 DataChannel 交给 Mux（9 字节帧）。在此期间 onmessage 归握手函数所有。
 */
export function ctlHandshake(dc, opts = {}) {
  return new Promise((resolve, reject) => {
    const timeoutMs = Number(opts.timeoutMs) || 15000
    let settled = false
    let timer = 0
    let onMessage = null
    const onClose = () => finish(new SdkError(ERR.CONNECT, 'data channel closed during ctl handshake'))
    const cleanup = () => {
      clearTimeout(timer)
      if (dc && dc.onmessage === onMessage) dc.onmessage = null
      if (dc && dc.onclose === onClose) dc.onclose = null
    }
    const finish = (err) => {
      if (settled) return
      settled = true
      cleanup()
      if (err) reject(err)
      else resolve()
    }
    if (!dc || typeof dc.send !== 'function') {
      finish(new SdkError(ERR.CONNECT, 'ctl handshake: missing data channel'))
      return
    }
    if (dc.readyState === 'closed' || dc.readyState === 'closing') {
      finish(new SdkError(ERR.CLOSED, 'data channel is closed'))
      return
    }
    timer = setTimeout(() => finish(new SdkError(ERR.TIMEOUT, `ctl handshake timeout after ${timeoutMs}ms`)), timeoutMs)
    onMessage = (ev) => {
      let m
      try {
        m = JSON.parse(decodeCtl(ev && ev.data))
      } catch (e) {
        finish(new SdkError(ERR.PROTOCOL, 'bad ctl handshake message: ' + ((e && e.message) || e)))
        return
      }
      if (!m || typeof m !== 'object') {
        finish(new SdkError(ERR.PROTOCOL, 'bad ctl handshake message'))
        return
      }
      if (m.type === 'error') {
        finish(new SdkError(ERR.CONNECT, 'peer rejected ctl handshake: ' + (m.error || 'error')))
        return
      }
      if (m.type === 'init' && m.proto === 'classic') {
        finish(null)
        return
      }
      finish(new SdkError(ERR.PROTOCOL, 'unexpected ctl handshake message: ' + JSON.stringify(m)))
    }
    dc.onmessage = onMessage
    dc.onclose = onClose
    try {
      dc.send(new TextEncoder().encode(JSON.stringify(CTL_INIT)))
    } catch (e) {
      finish(new SdkError(ERR.CONNECT, 'ctl handshake send failed: ' + ((e && e.message) || e)))
    }
  })
}