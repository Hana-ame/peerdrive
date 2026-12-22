// errors.js — SdkError + error codes.
// Server error codes mirror core.ErrCode (docs/spec/wire.md); ERR_* codes are raised client-side.

export const ERR = Object.freeze({
  // server (core.ErrCode)
  BAD_REQUEST: 'BAD_REQUEST',
  UNAUTHORIZED: 'UNAUTHORIZED',
  NOT_FOUND: 'NOT_FOUND',
  RANGE: 'RANGE',
  UNSUPPORTED: 'UNSUPPORTED',
  INTERNAL: 'INTERNAL',
  // client-side
  INVITE: 'ERR_INVITE',
  NO_SIGNAL: 'ERR_NO_SIGNAL',
  CONNECT: 'ERR_CONNECT',
  TIMEOUT: 'ERR_TIMEOUT',
  CLOSED: 'ERR_CLOSED',
  RESET: 'ERR_RESET',
  PROTOCOL: 'ERR_PROTOCOL',
  TRUNCATED: 'ERR_TRUNCATED',
  SHA_MISMATCH: 'ERR_SHA_MISMATCH',
  ENTRY_CHANGED: 'ERR_ENTRY_CHANGED',
  UNSUPPORTED_SAVE: 'ERR_UNSUPPORTED_SAVE',
  RESUME: 'ERR_RESUME',
  QUOTA: 'ERR_QUOTA',
  SIGNAL: 'ERR_SIGNAL',
  NO_WS: 'ERR_NO_WS',
  NO_RTC: 'ERR_NO_RTC',
})

export class SdkError extends Error {
  constructor(code, message, extra) {
    super(message || String(code || 'ERR_UNKNOWN'))
    this.name = 'SdkError'
    this.code = code || 'ERR_UNKNOWN'
    if (extra && typeof extra === 'object') Object.assign(this, extra)
  }
}