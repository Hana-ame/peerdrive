// rtc.js — browser is the offerer: RTCPeerConnection + createDataChannel('drive', {ordered:true}) → OFFER → ANSWER → DC open.
// 信令 payload 与 net/peerjs.go 的 pjSignal 对齐：
//   OFFER/ANSWER: {type:"data", connectionId, label, metadata, reliable, serialization, sdp:{type,sdp}}
//   CANDIDATE:    {type:"data", connectionId, candidate:{candidate,sdpMid,sdpMLineIndex,usernameFragment}}
// 我们只接受来自 pin 在 invite 里的 nodeId（src）与本次 connectionId 的信令。
import { SdkError, ERR } from './errors.js'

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
 *   -> Promise<{ pc, dc, connectionId, label, close() }>（DC open 时 resolve；失败/超时 reject ERR_CONNECT）。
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
    const label = opts.label || 'drive'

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