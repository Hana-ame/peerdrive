// chunk_reader.test.mjs — ChunkBodyReader 整块缓冲 / 块校验 / 重试 / 超时 / 取消 单测。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { ChunkBodyReader } from './index.js'
import { SdkError, ERR } from './errors.js'

const enc = new TextEncoder()
const sha = (bytes) => createHash('sha256').update(bytes).digest('hex')
const tick = (ms = 0) => new Promise((r) => setTimeout(r, ms))

function makeManifest(parts) {
  let off = 0
  const chunks = parts.map((part, i) => {
    const ch = { i, off, n: part.length, sha: sha(part) }
    off += part.length
    return ch
  })
  return {
    fileSha: sha(Buffer.concat(parts)),
    size: off,
    chunkSize: Math.max(...parts.map((p) => p.length)),
    chunkCount: chunks.length,
    chunks,
  }
}

function makeBody(pieces, opts = {}) {
  let i = 0
  return {
    closed: false,
    close() {
      this.closed = true
    },
    async read() {
      if (opts.hang) return new Promise(() => {})
      if (opts.failAt != null && i === opts.failAt) {
        i += 1
        throw opts.failErr || new SdkError(ERR.TRUNCATED, 'truncated')
      }
      if (i >= pieces.length) return null
      const piece = pieces[i]
      i += 1
      return piece
    },
  }
}

function makeRpc(handler) {
  const calls = []
  const rpc = {
    closed: false,
    calls,
    async openChunk(fileSha, idx) {
      calls.push(idx)
      return handler(fileSha, idx, rpc)
    },
  }
  return rpc
}

function okResponse(manifest, idx, body) {
  const ch = manifest.chunks[idx]
  return { header: { fileSha: manifest.fileSha, idx, sha: ch.sha, size: ch.n }, body }
}

describe('ChunkBodyReader — 整块缓冲与校验', () => {
  it('每次 read() 返回完整一块（不再返回半块），全部块读完返回 null', async () => {
    const p0 = enc.encode('abcdefgh')
    const p1 = enc.encode('ijkl')
    const manifest = makeManifest([p0, p1])
    const rpc = makeRpc(async (fileSha, idx) => {
      const part = idx === 0 ? p0 : p1
      const body = makeBody([part.subarray(0, 3), part.subarray(3, 6), part.subarray(6)])
      return okResponse(manifest, idx, body)
    })
    const reader = new ChunkBodyReader(rpc, manifest, { retryBaseMs: 0, idleTimeoutMs: 0 })
    assert.deepEqual(await reader.read(), p0)
    assert.deepEqual(await reader.read(), p1)
    assert.equal(await reader.read(), null)
    assert.deepEqual(rpc.calls, [0, 1])
  })

  it('块长度不足 → ERR_TRUNCATED 不重试超出上限后失败并关闭 reader', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    const rpc = makeRpc(async (fileSha, idx) => {
      const body = makeBody([p0.subarray(0, 7)])
      return okResponse(manifest, idx, body)
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 2, retryBaseMs: 0, idleTimeoutMs: 0 })
    await assert.rejects(() => reader.read(), (e) => e.code === ERR.TRUNCATED)
    assert.equal(rpc.calls.length, 2)
    assert.equal(reader.closed, true)
  })

  it('header sha/size 与 manifest 不符 → ERR_PROTOCOL，不重试', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    let closed = false
    const rpc = makeRpc(async (fileSha, idx) => {
      const body = {
        close() {
          closed = true
        },
        async read() {
          return null
        },
      }
      return { header: { fileSha, idx, sha: '0'.repeat(64), size: p0.length }, body }
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 3, retryBaseMs: 0, idleTimeoutMs: 0 })
    await assert.rejects(() => reader.read(), (e) => e.code === ERR.PROTOCOL)
    assert.equal(rpc.calls.length, 1)
    assert.equal(closed, true)
    assert.equal(reader.closed, true)
  })

  it('超大块（>1 MiB）→ 分配前拒绝 ERR_PROTOCOL，避免恶意 manifest 打爆内存', async () => {
    const manifest = {
      fileSha: 'a'.repeat(64),
      size: (1 << 20) + 1,
      chunkSize: (1 << 20) + 1,
      chunkCount: 1,
      chunks: [{ i: 0, off: 0, n: (1 << 20) + 1, sha: 'b'.repeat(64) }],
    }
    const rpc = makeRpc(async () => {
      throw new Error('should not call openChunk')
    })
    const reader = new ChunkBodyReader(rpc, manifest, { retryBaseMs: 0, idleTimeoutMs: 0 })
    await assert.rejects(() => reader.read(), (e) => e.code === ERR.PROTOCOL)
    assert.equal(rpc.calls.length, 0)
    assert.equal(reader.closed, true)
  })
})

describe('ChunkBodyReader — 单块自动重试', () => {
  it('第 2 块首次读取截断 → 只重试 idx=1 并成功，最终字节完整', async () => {
    const p0 = enc.encode('abcdefgh')
    const p1 = enc.encode('ijklmnop')
    const manifest = makeManifest([p0, p1])
    let idx1Attempts = 0
    let abortedBody = null
    const rpc = makeRpc(async (fileSha, idx) => {
      if (idx === 0) return okResponse(manifest, 0, makeBody([p0]))
      idx1Attempts += 1
      if (idx1Attempts === 1) {
        abortedBody = makeBody([p1.subarray(0, 3)])
        return okResponse(manifest, 1, abortedBody)
      }
      return okResponse(manifest, 1, makeBody([p1.subarray(0, 4), p1.subarray(4)]))
    })
    const reader = new ChunkBodyReader(rpc, manifest, { retryBaseMs: 0, idleTimeoutMs: 0 })
    assert.deepEqual(await reader.read(), p0)
    assert.deepEqual(await reader.read(), p1)
    assert.equal(await reader.read(), null)
    assert.deepEqual(rpc.calls, [0, 1, 1])
    assert.equal(idx1Attempts, 2)
    assert.equal(abortedBody.closed, true)
  })

  it('块 sha 不符（第一次脏字节）→ 重试同块，坏字节不返回给调用方', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    let attempts = 0
    const rpc = makeRpc(async (fileSha, idx) => {
      attempts += 1
      if (attempts === 1) {
        const bad = new Uint8Array(p0)
        bad[0] ^= 0xff
        return okResponse(manifest, idx, makeBody([bad]))
      }
      return okResponse(manifest, idx, makeBody([p0.subarray(0, 5), p0.subarray(5)]))
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 3, retryBaseMs: 0, idleTimeoutMs: 0 })
    assert.deepEqual(await reader.read(), p0)
    assert.equal(attempts, 2)
    assert.equal(await reader.read(), null)
  })

  it('块持续篡改 → 达到上限后 reject ERR_SHA_MISMATCH 并关闭 reader', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    let attempts = 0
    const rpc = makeRpc(async (fileSha, idx) => {
      attempts += 1
      const bad = new Uint8Array(p0)
      bad[0] ^= 0xff
      return okResponse(manifest, idx, makeBody([bad]))
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 3, retryBaseMs: 0, idleTimeoutMs: 0 })
    await assert.rejects(() => reader.read(), (e) => e.code === ERR.SHA_MISMATCH)
    assert.equal(attempts, 3)
    assert.equal(reader.closed, true)
    await assert.rejects(() => reader.read(), (e) => e.code === ERR.CLOSED)
  })

  it('流级 ERR_CLOSED（rpc 未关闭）→ 重试同块', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    let attempts = 0
    const rpc = makeRpc(async (fileSha, idx) => {
      attempts += 1
      if (attempts === 1) {
        const body = makeBody([], { failAt: 0, failErr: new SdkError(ERR.CLOSED, 'stream closed') })
        return okResponse(manifest, idx, body)
      }
      return okResponse(manifest, idx, makeBody([p0]))
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 3, retryBaseMs: 0, idleTimeoutMs: 0 })
    assert.deepEqual(await reader.read(), p0)
    assert.equal(attempts, 2)
  })

  it('不可重试错误（NOT_FOUND）→ 不重试，直接关闭并抛出', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    const rpc = makeRpc(async () => {
      throw new SdkError(ERR.NOT_FOUND, 'chunk not found')
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 3, retryBaseMs: 0, idleTimeoutMs: 0 })
    await assert.rejects(() => reader.read(), (e) => e.code === ERR.NOT_FOUND)
    assert.equal(rpc.calls.length, 1)
    assert.equal(reader.closed, true)
  })

  it('rpc.closed → 不重试、不等退避，直接失败', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    const rpc = makeRpc(async (fileSha, idx, r) => {
      r.closed = true
      throw new SdkError(ERR.TIMEOUT, 'open timeout')
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 3, retryBaseMs: 60000, idleTimeoutMs: 0 })
    const t0 = Date.now()
    await assert.rejects(() => reader.read(), (e) => e.code === ERR.TIMEOUT)
    assert.equal(rpc.calls.length, 1)
    assert.ok(Date.now() - t0 < 1000)
  })
})

describe('ChunkBodyReader — 空闲超时与取消', () => {
  it('块读取挂起 → 空闲超时后重试同块并成功', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    let attempts = 0
    let hangingBody = null
    const rpc = makeRpc(async (fileSha, idx) => {
      attempts += 1
      if (attempts === 1) {
        hangingBody = makeBody([], { hang: true })
        return okResponse(manifest, idx, hangingBody)
      }
      return okResponse(manifest, idx, makeBody([p0]))
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 2, retryBaseMs: 0, idleTimeoutMs: 15 })
    assert.deepEqual(await reader.read(), p0)
    assert.equal(attempts, 2)
    assert.equal(hangingBody.closed, true)
  })

  it('openChunk 挂起后超时 → 重试新块；迟到的 body 会被关闭', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    let attempts = 0
    let lateBody = null
    const rpc = makeRpc(async (fileSha, idx) => {
      attempts += 1
      if (attempts === 1) {
        await tick(40)
        lateBody = makeBody([p0])
        return okResponse(manifest, idx, lateBody)
      }
      return okResponse(manifest, idx, makeBody([p0]))
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 2, retryBaseMs: 0, idleTimeoutMs: 10 })
    assert.deepEqual(await reader.read(), p0)
    assert.equal(attempts, 2)
    await tick(60)
    assert.equal(lateBody.closed, true)
  })

  it('重试退避期间 close() → 读取立即 reject ERR_CLOSED，不留长定时器', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    const rpc = makeRpc(async () => {
      throw new SdkError(ERR.TIMEOUT, 'timeout')
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 3, retryBaseMs: 5000, idleTimeoutMs: 0 })
    const p = reader.read()
    await tick(5)
    assert.equal(rpc.calls.length, 1)
    const t0 = Date.now()
    reader.close()
    await assert.rejects(p, (e) => e.code === ERR.CLOSED)
    assert.ok(Date.now() - t0 < 1000)
    assert.equal(reader.closed, true)
  })

  it('读取途中的 body 挂起时 close() → 立即 reject ERR_CLOSED 且关闭当前 body', async () => {
    const p0 = enc.encode('abcdefgh')
    const manifest = makeManifest([p0])
    let body = null
    const rpc = makeRpc(async (fileSha, idx) => {
      body = makeBody([], { hang: true })
      return okResponse(manifest, idx, body)
    })
    const reader = new ChunkBodyReader(rpc, manifest, { maxAttempts: 3, retryBaseMs: 0, idleTimeoutMs: 10000 })
    const p = reader.read()
    await tick(5)
    reader.close()
    await assert.rejects(p, (e) => e.code === ERR.CLOSED)
    assert.equal(body.closed, true)
  })
})