// invite.js — parse `p2pdrive://<nodeID>?s=<signal>&t=<token>&p=<proto>&d=<host:port>&d=...` (约定.md §3).
import { SdkError, ERR } from './errors.js'

export const INVITE_SCHEME = 'p2pdrive'
const NODE_ID_RE = /^[0-9a-f]{32}$/i

/** parseInvite(uri) -> { nodeId, signal, token, proto, direct, directs, uri } ; 缺省字段为空串/空数组（与 Go identity.Invite 同义）。 */
export function parseInvite(uri) {
  if (typeof uri !== 'string') throw new SdkError(ERR.INVITE, 'invite must be a string')
  const raw = uri.trim()
  if (!raw) throw new SdkError(ERR.INVITE, 'empty invite')
  let u
  try {
    u = new URL(raw)
  } catch (e) {
    throw new SdkError(ERR.INVITE, 'bad invite url: ' + ((e && e.message) || e))
  }
  if (u.protocol !== INVITE_SCHEME + ':') throw new SdkError(ERR.INVITE, 'invite scheme must be p2pdrive://')
  // u.host（含 :port 若有）而不是 hostname：p2pdrive://<32hex>:123 应当被拒（与 Go ParseInvite 的 len(u.Host)==32 对齐）。
  const nodeId = String(u.host || '').toLowerCase()
  if (!NODE_ID_RE.test(nodeId)) throw new SdkError(ERR.INVITE, `nodeID must be 32 hex chars, got "${u.host || ''}"`)
  const pick = (k) => {
    const v = u.searchParams.get(k)
    return v == null ? '' : v
  }
  const seen = new Set()
  const directs = []
  for (const rawD of u.searchParams.getAll('d')) {
    const d = rawD.trim()
    if (!d || seen.has(d)) continue
    seen.add(d)
    directs.push(d)
  }
  const direct = directs.length > 0 ? directs[0] : ''
  // p= 是节点监听的传输协议（quic|hy2|classic）；浏览器只支持 classic（WebRTC），此字段仅作展示/诊断。
  const proto = pick('p').trim().toLowerCase()
  return { nodeId, signal: pick('s'), token: pick('t'), proto, direct, directs, uri: raw }
}