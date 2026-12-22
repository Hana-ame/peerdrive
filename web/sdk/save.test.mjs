// save.test.mjs — 校验保存：FSA 流式写盘 + Blob 回退（注入假 env，不需要浏览器）。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { saveStream, defaultSaveEnv } from './save.js'

const enc = new TextEncoder()
const sha256Of = (chunks) => {
  const h = createHash('sha256')
  for (const c of chunks) h.update(c)
  return h.digest('hex')
}
const bodyOf = (chunks) => {
  let i = 0
  return {
    read: async () => (i < chunks.length ? chunks[i++] : null),
  }
}
const concatAll = (chunks) => {
  let total = 0
  for (const c of chunks) total += c.length
  const out = new Uint8Array(total)
  let off = 0
  for (const c of chunks) {
    out.set(c, off)
    off += c.length
  }
  return out
}

function fakeFsaEnv() {
  const state = { suggestedName: null, writes: [], closed: 0, aborted: 0 }
  const env = {
    showSaveFilePicker: async (opts) => {
      state.suggestedName = opts.suggestedName
      return {
        createWritable: async () => ({
          write: async (chunk) => {
            state.writes.push(new Uint8Array(chunk))
          },
          close: async () => {
            state.closed++
          },
          abort: async () => {
            state.aborted++
          },
        }),
      }
    },
    document: null,
    URL: null,
    Blob: null,
    setTimeout: null,
  }
  return { env, state }
}

function fakeBlobEnv() {
  const state = { clicks: [], created: null, revoked: [] }
  class FakeURL {
    static createObjectURL(blob) {
      state.created = blob
      return 'blob:fake-1'
    }
    static revokeObjectURL(u) {
      state.revoked.push(u)
    }
  }
  const doc = {
    createElement: (tag) => ({
      tag,
      href: '',
      download: '',
      click() {
        state.clicks.push(this)
      },
    }),
    body: { appendChild() {}, removeChild() {} },
  }
  const env = { showSaveFilePicker: null, document: doc, URL: FakeURL, Blob: globalThis.Blob, setTimeout: null }
  return { env, state }
}

describe('save/saveStream — File System Access 流式写盘', () => {
  it('分块 write + 增量 sha + 进度；校验通过才 close()', async () => {
    const chunks = [enc.encode('hello '), enc.encode('world'), enc.encode('!')]
    const sha = sha256Of(chunks)
    const { env, state } = fakeFsaEnv()
    const progress = []
    const res = await saveStream({
      body: bodyOf(chunks),
      sha,
      size: 12,
      name: 'a.txt',
      env,
      onProgress: (p) => progress.push(p),
    })
    assert.deepEqual(res, { bytes: 12, shaOk: true, name: 'a.txt', via: 'fsa' })
    assert.equal(state.suggestedName, 'a.txt')
    assert.equal(state.closed, 1)
    assert.equal(state.aborted, 0)
    assert.equal(state.writes.length, 3)
    assert.deepEqual(concatAll(state.writes), concatAll(chunks))
    assert.deepEqual(progress.map((p) => p.phase), ['download', 'download', 'download', 'done'])
    assert.equal(progress[0].done, 6)
    assert.equal(progress[0].total, 12)
    assert.equal(progress[3].done, 12)
  })

  it('sha 不符 → ERR_SHA_MISMATCH，abort() 丢弃临时写（不 close 提交）', async () => {
    const chunks = [enc.encode('hello '), enc.encode('world!')]
    const { env, state } = fakeFsaEnv()
    const wrong = sha256Of([enc.encode('other content')])
    await assert.rejects(
      () => saveStream({ body: bodyOf(chunks), sha: wrong, size: 12, name: 'a.txt', env }),
      (e) => e.code === 'ERR_SHA_MISMATCH' && e.name === 'SdkError',
    )
    assert.equal(state.aborted, 1)
    assert.equal(state.closed, 0)
  })

  it('长度不符（sha 对但 size 声明错）→ ERR_SHA_MISMATCH', async () => {
    const chunks = [enc.encode('abc')]
    const { env, state } = fakeFsaEnv()
    await assert.rejects(
      () => saveStream({ body: bodyOf(chunks), sha: sha256Of(chunks), size: 4, name: 'a.bin', env }),
      (e) => e.code === 'ERR_SHA_MISMATCH',
    )
    assert.equal(state.aborted, 1)
    assert.equal(state.closed, 0)
  })

  it('读流出错（半截）→ 原样抛出并 abort()', async () => {
    const { env, state } = fakeFsaEnv()
    let n = 0
    const body = {
      read: async () => {
        if (n++ === 0) return enc.encode('ab')
        const e = new Error('truncated')
        e.code = 'ERR_TRUNCATED'
        throw e
      },
    }
    await assert.rejects(() => saveStream({ body, sha: sha256Of([enc.encode('abcd')]), size: 4, name: 'a', env }), (e) => e.code === 'ERR_TRUNCATED')
    assert.equal(state.aborted, 1)
    assert.equal(state.closed, 0)
  })

  it('空文件（size=0）也能保存：sha = 空串摘要', async () => {
    const { env, state } = fakeFsaEnv()
    const res = await saveStream({ body: bodyOf([]), sha: sha256Of([]), size: 0, name: 'empty.bin', env })
    assert.equal(res.bytes, 0)
    assert.equal(res.shaOk, true)
    assert.equal(state.closed, 1)
  })

  it('非法 sha 参数 → ERR_PROTOCOL；缺 body → ERR_PROTOCOL', async () => {
    await assert.rejects(() => saveStream({ body: bodyOf([]), sha: 'xyz', size: 0, env: fakeFsaEnv().env }), (e) => e.code === 'ERR_PROTOCOL')
    await assert.rejects(() => saveStream({ sha: 'a'.repeat(64), size: 0, env: fakeFsaEnv().env }), (e) => e.code === 'ERR_PROTOCOL')
  })
})

describe('save/saveStream — Blob 回退（无 showSaveFilePicker）', () => {
  it('校验通过后创建 Blob、触发 <a download> 点击、回收 objectURL', async () => {
    const chunks = [enc.encode('fallback '), enc.encode('path')]
    const { env, state } = fakeBlobEnv()
    const res = await saveStream({ body: bodyOf(chunks), sha: sha256Of(chunks), size: 13, name: 'b.txt', env })
    assert.equal(res.via, 'blob')
    assert.equal(res.downloaded, true)
    assert.equal(res.bytes, 13)
    assert.equal(state.clicks.length, 1)
    assert.equal(state.clicks[0].download, 'b.txt')
    assert.equal(state.clicks[0].href, 'blob:fake-1')
    assert.equal(await state.created.text(), 'fallback path')
    assert.deepEqual(state.revoked, ['blob:fake-1'])
  })

  it('sha 不符 → ERR_SHA_MISMATCH，不创建下载', async () => {
    const chunks = [enc.encode('evil bytes')]
    const { env, state } = fakeBlobEnv()
    await assert.rejects(
      () => saveStream({ body: bodyOf(chunks), sha: sha256Of([enc.encode('good bytes')]), size: 10, name: 'b.txt', env }),
      (e) => e.code === 'ERR_SHA_MISMATCH',
    )
    assert.equal(state.clicks.length, 0)
    assert.equal(state.created, null)
  })
})

describe('save/defaultSaveEnv', () => {
  it('Node 里没有 showSaveFilePicker → null', () => {
    const env = defaultSaveEnv()
    assert.equal(env.showSaveFilePicker, null)
    assert.equal(typeof env.setTimeout, 'function')
  })
})