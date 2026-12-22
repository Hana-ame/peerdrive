// save.js — 校验保存：showSaveFilePicker 流式写盘；没有 API 时 Blob 回退（校验通过才触发下载）。
// 两条路径都边收边算增量 SHA-256，整文件 sha 与 size 都对上才算成功（不符 → ERR_SHA_MISMATCH）。
import { SdkError, ERR } from './errors.js'
import { Sha256 } from './sha256.js'

/** defaultSaveEnv() — 默认真实浏览器环境（测试可注入假 env）。 */
export function defaultSaveEnv() {
  const g = globalThis
  return {
    showSaveFilePicker: typeof g.showSaveFilePicker === 'function' ? g.showSaveFilePicker.bind(g) : null,
    document: g.document || null,
    URL: g.URL || null,
    Blob: g.Blob || null,
    setTimeout: (fn, ms) => setTimeout(fn, ms),
  }
}

/**
 * saveStream({ body, sha, size, name, onProgress?, env? })
 *   body.read() -> Promise<Uint8Array|null>；返回 { bytes, shaOk:true, name, via:'fsa'|'blob' }。
 * FSA 路径：createWritable() 先写临时区，close() 才提交；所以在 close() 之前比对 sha，不符则 abort() 丢弃。
 */
export async function saveStream(opts = {}) {
  const body = opts.body
  const env = opts.env || defaultSaveEnv()
  const onProgress = typeof opts.onProgress === 'function' ? opts.onProgress : null
  if (!body || typeof body.read !== 'function') throw new SdkError(ERR.PROTOCOL, 'saveStream: body reader required')
  const expected = String(opts.sha || '').toLowerCase()
  if (!/^[0-9a-f]{64}$/.test(expected)) throw new SdkError(ERR.PROTOCOL, 'saveStream: expected sha256 (64 hex) required')
  const total = Number(opts.size)
  const hasTotal = Number.isFinite(total) && total >= 0
  const fileName = String(opts.name || 'download')
  const hash = new Sha256()
  let done = 0
  const report = (phase) => {
    if (!onProgress) return
    try {
      onProgress({ phase, done, total: hasTotal ? total : done })
    } catch {}
  }
  const mismatch = (got) =>
    new SdkError(ERR.SHA_MISMATCH, `sha256 mismatch: got ${got} (${done} bytes), want ${expected} (${hasTotal ? total : '?'} bytes)`)

  if (typeof env.showSaveFilePicker === 'function') {
    const handle = await env.showSaveFilePicker({ suggestedName: fileName })
    const writable = await handle.createWritable()
    let closed = false
    try {
      for (;;) {
        const chunk = await body.read()
        if (chunk === null || chunk === undefined) break
        if (!chunk.length) continue
        hash.update(chunk)
        await writable.write(chunk)
        done += chunk.length
        report('download')
      }
      const got = hash.digestHex()
      if ((hasTotal && done !== total) || got !== expected) throw mismatch(got)
      await writable.close()
      closed = true
      report('done')
      return { bytes: done, shaOk: true, name: fileName, via: 'fsa' }
    } catch (e) {
      if (!closed) {
        try {
          await writable.abort()
        } catch {}
      }
      throw e
    }
  }

  // ---- Blob 回退：先收齐、校验通过、再触发下载 ----
  const BlobCtor = env.Blob || globalThis.Blob
  if (typeof BlobCtor !== 'function') throw new SdkError(ERR.UNSUPPORTED_SAVE, 'no way to save: showSaveFilePicker/Blob unavailable')
  if (!env.URL || typeof env.URL.createObjectURL !== 'function') throw new SdkError(ERR.UNSUPPORTED_SAVE, 'URL.createObjectURL unavailable')
  const doc = env.document
  if (!doc || typeof doc.createElement !== 'function') throw new SdkError(ERR.UNSUPPORTED_SAVE, 'document unavailable for Blob download')
  const chunks = []
  for (;;) {
    const chunk = await body.read()
    if (chunk === null || chunk === undefined) break
    if (!chunk.length) continue
    hash.update(chunk)
    chunks.push(chunk)
    done += chunk.length
    report('download')
  }
  const got = hash.digestHex()
  if ((hasTotal && done !== total) || got !== expected) throw mismatch(got)
  const blob = new BlobCtor(chunks, { type: 'application/octet-stream' })
  const url = env.URL.createObjectURL(blob)
  const a = doc.createElement('a')
  a.href = url
  a.download = fileName
  a.rel = 'noopener'
  if (doc.body && typeof doc.body.appendChild === 'function') doc.body.appendChild(a)
  try {
    a.click()
  } finally {
    if (doc.body && typeof doc.body.removeChild === 'function') {
      try {
        doc.body.removeChild(a)
      } catch {}
    }
  }
  const revoke = () => {
    try {
      env.URL.revokeObjectURL(url)
    } catch {}
  }
  if (typeof env.setTimeout === 'function') env.setTimeout(revoke, 1000)
  else revoke()
  report('done')
  return { bytes: done, shaOk: true, name: fileName, via: 'blob', downloaded: true }
}