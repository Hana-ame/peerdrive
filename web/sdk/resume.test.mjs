// resume.test.mjs — P1b 路线 A：OPFS .part + IndexedDB 元数据 + 刷新后续传。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  canUsePersistentResume,
  discardResumeTask,
  listResumeTasks,
  resumeBitmapGet,
  resumeBitmapNew,
  resumeBitmapPrefix,
  resumeBitmapSet,
  saveWithOpfsResume,
} from './resume.js'
import { fakeSaveEnv, sha256Hex, concatBytesChunks } from './resume_test_helpers.mjs'

const enc = new TextEncoder()
const CONTENT = enc.encode(('hello peerdrive resume! 0123456789 abcdefghijklmnopqrstuvwxyz '.repeat(2)).trim())
const SHA = sha256Hex(CONTENT)

function buildManifest(content, chunkSize) {
  const chunks = []
  let off = 0
  let i = 0
  while (off < content.length) {
    const part = content.subarray(off, Math.min(content.length, off + chunkSize))
    chunks.push({ i, off, n: part.length, sha: sha256Hex(part) })
    off += part.length
    i += 1
  }
  return { fileSha: sha256Hex(content), size: content.length, chunkSize, chunkCount: chunks.length, chunks }
}

function makeSource(content, chunkSize, opts = {}) {
  const manifest = chunkSize > 0 ? buildManifest(content, chunkSize) : null
  const log = { manifestCalls: 0, reads: [], openBodyStarts: [] }
  const failCode = opts.failCode || 'ERR_CLOSED'
  function openBody({ off = 0, startIndex = 0, manifest: providedManifest = null } = {}) {
    log.openBodyStarts.push({ off, startIndex, hasManifest: Boolean(providedManifest) })
    if (chunkSize > 0 && off === 0) {
      const man = providedManifest || manifest
      if (!providedManifest) log.manifestCalls += 1
      let idx = startIndex
      let reads = 0
      const body = {
        read: async () => {
          if (opts.failAt !== undefined && reads >= opts.failAt) {
            const err = new Error('simulated read failure')
            err.code = failCode
            throw err
          }
          if (idx >= man.chunks.length) return null
          const ch = man.chunks[idx]
          idx += 1
          reads += 1
          const bytes = new Uint8Array(content.subarray(ch.off, ch.off + ch.n))
          if (opts.corrupt) bytes[0] ^= 0xff
          log.reads.push(ch.i)
          return bytes
        },
        close() {},
      }
      return { body, mode: 'chunk', manifest: man }
    }
    let pos = off
    let reads = 0
    const pieceSize = opts.pieceSize || 16
    const body = {
      read: async () => {
        if (opts.failAt !== undefined && reads >= opts.failAt) {
          const err = new Error('simulated read failure')
          err.code = failCode
          throw err
        }
        if (pos >= content.length) return null
        const end = Math.min(content.length, pos + pieceSize)
        const bytes = new Uint8Array(content.subarray(pos, end))
        log.reads.push([pos, bytes.length])
        pos = end
        reads += 1
        if (opts.corrupt) bytes[0] ^= 0xff
        return bytes
      },
      close() {},
    }
    return { body, mode: 'blob', manifest: null }
  }
  function makeResumable(body, mode, man, start = {}) {
    let nextIndex = Number(start.nextIndex) || 0
    let bytesRead = Number(start.bytesRead) || 0
    return {
      read: async () => {
        const piece = await body.read()
        if (piece) {
          if (mode === 'chunk') nextIndex += 1
          else bytesRead += piece.length
        }
        return piece
      },
      close() {},
      checkpoint: () => ({ mode, nextIndex, bytesRead }),
    }
  }
  return { openBody, makeResumable, manifest, log }
}

function commonOpts(env, source, extra = {}) {
  return {
    env,
    inviteKey: 'invite-key-1',
    collection: 'col',
    entry: { path: 'dir/a.bin', sha: SHA, size: CONTENT.length },
    name: 'a.bin',
    meta: { path: 'col/dir/a.bin', name: 'a.bin', sha: SHA, size: CONTENT.length },
    openBody: source.openBody,
    makeResumable: source.makeResumable,
    ...extra,
  }
}

describe('resume/bitmap', () => {
  it('按位设置 / 读取 / 连续前缀计数', () => {
    const bm = resumeBitmapNew(10)
    assert.equal(bm.length, 2)
    assert.equal(resumeBitmapGet(bm, 0), false)
    resumeBitmapSet(bm, 0)
    resumeBitmapSet(bm, 1)
    assert.equal(resumeBitmapGet(bm, 1), true)
    assert.equal(resumeBitmapPrefix(bm, 10), 2)
    resumeBitmapSet(bm, 3)
    assert.equal(resumeBitmapPrefix(bm, 10), 2)
  })
})

describe('resume/P1b 路线 A — OPFS + IndexedDB', () => {
  it('块模式下载中途失败保留 .part；再次 save 从下一块续传并校验落盘', async () => {
    const { env, saved, opfs } = fakeSaveEnv()
    const chunkSize = 16
    const first = makeSource(CONTENT, chunkSize, { failAt: 2 })
    const progress1 = []
    await assert.rejects(
      () => saveWithOpfsResume(commonOpts(env, first, { onProgress: (p) => progress1.push(p) })),
      (e) => e.code === 'ERR_CLOSED',
    )
    assert.deepEqual(first.log.reads, [0, 1])
    assert.equal(saved.length, 0)
    const tasks = await listResumeTasks(env, 'invite-key-1')
    assert.equal(tasks.length, 1)
    assert.equal(tasks[0].mode, 'chunk')
    assert.equal(tasks[0].nextIndex, 2)
    assert.equal(tasks[0].bitmap instanceof Uint8Array, true)
    assert.equal(resumeBitmapPrefix(tasks[0].bitmap, tasks[0].chunkCount), 2)
    assert.equal(opfs.files.size, 1)

    const second = makeSource(CONTENT, chunkSize)
    const progress2 = []
    const res = await saveWithOpfsResume(commonOpts(env, second, { onProgress: (p) => progress2.push(p) }))
    assert.equal(res.bytes, CONTENT.length)
    assert.equal(res.shaOk, true)
    assert.equal(second.log.manifestCalls, 1)
    // 先 off=0/startIndex=0 取 manifest，再从 startIndex=2 续读；不会重复拉 0/1 块。
    assert.deepEqual(second.log.reads, Array.from({ length: second.manifest.chunkCount - 2 }, (_, i) => i + 2))
    assert.ok(progress2.some((p) => p.phase === 'download' && p.resumed === true && p.done === 32))
    assert.ok(progress2.some((p) => p.phase === 'export'))
    assert.ok(progress2.some((p) => p.phase === 'done' && p.shaOk === true))
    assert.equal(saved.length, 1)
    assert.equal(saved[0].name, 'a.bin')
    assert.deepEqual(concatBytesChunks(saved[0].chunks), CONTENT)
    assert.equal((await listResumeTasks(env, 'invite-key-1')).length, 0)
    assert.equal(opfs.files.size, 0)
  })

  it('blob 模式按字节偏移续传（无 chunk.v1）', async () => {
    const { env, saved, opfs } = fakeSaveEnv()
    const first = makeSource(CONTENT, 0, { failAt: 2, pieceSize: 16 })
    await assert.rejects(() => saveWithOpfsResume(commonOpts(env, first)), (e) => e.code === 'ERR_CLOSED')
    const tasks = await listResumeTasks(env, 'invite-key-1')
    assert.equal(tasks.length, 1)
    assert.equal(tasks[0].mode, 'blob')
    assert.equal(tasks[0].done, 32)

    const second = makeSource(CONTENT, 0, { pieceSize: 16 })
    const res = await saveWithOpfsResume(commonOpts(env, second))
    assert.equal(res.bytes, CONTENT.length)
    assert.equal(second.log.openBodyStarts[0].off, 32)
    assert.equal(second.log.reads[0][0], 32)
    assert.deepEqual(concatBytesChunks(saved[0].chunks), CONTENT)
    assert.equal(opfs.files.size, 0)
  })

  it('最终 sha 校验失败 → 清理 .part 与元数据，不产出目标文件', async () => {
    const { env, saved, opfs } = fakeSaveEnv()
    const src = makeSource(CONTENT, 16, { corrupt: true })
    await assert.rejects(() => saveWithOpfsResume(commonOpts(env, src)), (e) => e.code === 'ERR_SHA_MISMATCH')
    assert.equal(saved.length, 0)
    assert.equal((await listResumeTasks(env, 'invite-key-1')).length, 0)
    assert.equal(opfs.files.size, 0)
  })

  it('用户取消保存位置（AbortError）→ 清理 .part 与元数据', async () => {
    const { env, state, opfs } = fakeSaveEnv()
    state.abortPicker = true
    const src = makeSource(CONTENT, 16)
    await assert.rejects(() => saveWithOpfsResume(commonOpts(env, src)), (e) => e.name === 'AbortError')
    assert.equal((await listResumeTasks(env, 'invite-key-1')).length, 0)
    assert.equal(opfs.files.size, 0)
  })

  it('entry 变化（ERR_ENTRY_CHANGED）→ 清理旧进度', async () => {
    const { env, opfs } = fakeSaveEnv()
    const src = makeSource(CONTENT, 16, { failAt: 2, failCode: 'ERR_ENTRY_CHANGED' })
    await assert.rejects(() => saveWithOpfsResume(commonOpts(env, src)), (e) => e.code === 'ERR_ENTRY_CHANGED')
    assert.equal((await listResumeTasks(env, 'invite-key-1')).length, 0)
    assert.equal(opfs.files.size, 0)
  })

  it('已有 .part 校验不通过 → 丢弃并从头重新下载', async () => {
    const { env, saved, opfs } = fakeSaveEnv()
    const first = makeSource(CONTENT, 16, { failAt: 2 })
    await assert.rejects(() => saveWithOpfsResume(commonOpts(env, first)), (e) => e.code === 'ERR_CLOSED')
    const partName = Array.from(opfs.files.keys())[0]
    assert.ok(partName)
    const bad = new Uint8Array(opfs.files.get(partName))
    bad[0] ^= 0xff
    opfs.files.set(partName, bad)

    const second = makeSource(CONTENT, 16)
    const res = await saveWithOpfsResume(commonOpts(env, second))
    assert.equal(res.bytes, CONTENT.length)
    assert.deepEqual(second.log.reads, Array.from({ length: second.manifest.chunkCount }, (_, i) => i))
    assert.deepEqual(concatBytesChunks(saved[0].chunks), CONTENT)
    assert.equal(opfs.files.size, 0)
  })

  it('list / discard 可列出并回收未完成任务', async () => {
    const { env, opfs } = fakeSaveEnv()
    const src = makeSource(CONTENT, 16, { failAt: 1 })
    await assert.rejects(() => saveWithOpfsResume(commonOpts(env, src)), (e) => e.code === 'ERR_CLOSED')
    const tasks = await listResumeTasks(env, 'invite-key-1')
    assert.equal(tasks.length, 1)
    assert.equal(opfs.files.size, 1)
    await discardResumeTask(env, tasks[0])
    assert.equal((await listResumeTasks(env, 'invite-key-1')).length, 0)
    assert.equal(opfs.files.size, 0)
  })

  it('canUsePersistentResume 判定 OPFS + IndexedDB 能力', () => {
    assert.equal(canUsePersistentResume({ storage: null, indexedDB: null }), false)
    const { env } = fakeSaveEnv()
    assert.equal(canUsePersistentResume(env), true)
  })
})