// resume.js — P1b 刷新后续传：OPFS `.part`（Worker sync access handle）+ IndexedDB 元数据。
// 浏览器支持时，Client.save({resume:true}) 先把字节写入 OPFS 临时区并在每个块/片段 checkpoint；
// 完成后整文件 sha256 校验，再由 exportStaged() 通过 showSaveFilePicker 或 Blob 回退导出到用户文件。
import { SdkError, ERR } from './errors.js'
import { Sha256 } from './sha256.js'

const DB_NAME = 'p2pdrive-resume'
const STORE_NAME = 'tasks'
const DIR_NAME = 'p2pdrive-resume'
const COPY_CHUNK = 1 << 20

// Worker 内不能 import，所以把 OPFS 同步句柄逻辑作为字符串传进去。
const OPFS_WORKER_SRC = `
const DIR = 'p2pdrive-resume'
const handles = new Map()
async function fileHandle(name, create) {
  const root = await navigator.storage.getDirectory()
  const dir = await root.getDirectoryHandle(DIR, { create: true })
  return dir.getFileHandle(name, { create })
}
async function openHandle(name, done, reset) {
  let h = handles.get(name)
  if (!h) {
    const fh = await fileHandle(name, true)
    if (typeof fh.createSyncAccessHandle !== 'function') throw new Error('createSyncAccessHandle unavailable')
    h = await fh.createSyncAccessHandle()
    handles.set(name, h)
  }
  let size = h.getSize()
  if (reset) {
    h.truncate(0)
    h.flush()
    size = 0
  } else if (size < done) {
    throw new Error('part missing (' + size + ' < ' + done + ')')
  } else if (size > done) {
    h.truncate(done)
    h.flush()
  }
  return h
}
async function sizeOf(name) {
  const h = handles.get(name)
  if (h) return h.getSize()
  try {
    const fh = await fileHandle(name, false)
    const file = await fh.getFile()
    return file.size
  } catch (e) {
    return -1
  }
}
self.onmessage = async (ev) => {
  const msg = ev.data || {}
  const id = msg.id
  try {
    let value
    if (msg.op === 'ping') {
      value = true
    } else if (msg.op === 'open') {
      const h = await openHandle(msg.name, Number(msg.done) || 0, Boolean(msg.reset))
      value = h.getSize()
    } else if (msg.op === 'write') {
      const h = handles.get(msg.name)
      if (!h) throw new Error('part is not open')
      const buf = new Uint8Array(msg.data)
      let off = 0
      while (off < buf.byteLength) {
        const n = h.write(off === 0 ? buf : buf.subarray(off), { at: (Number(msg.at) || 0) + off })
        if (!(n > 0)) throw new Error('opfs write made no progress')
        off += n
      }
      h.flush()
      value = off
    } else if (msg.op === 'size') {
      value = await sizeOf(msg.name)
    } else if (msg.op === 'close') {
      const h = handles.get(msg.name)
      if (h) {
        handles.delete(msg.name)
        try { h.close() } catch {}
      }
      value = true
    } else if (msg.op === 'remove') {
      const h = handles.get(msg.name)
      if (h) {
        handles.delete(msg.name)
        try { h.close() } catch {}
      }
      const root = await navigator.storage.getDirectory()
      const dir = await root.getDirectoryHandle(DIR, { create: true })
      try { await dir.removeEntry(msg.name) } catch (e) { if (!e || e.name !== 'NotFoundError') throw e }
      value = true
    } else {
      throw new Error('unknown op ' + msg.op)
    }
    self.postMessage({ id, ok: true, value })
  } catch (e) {
    self.postMessage({ id, ok: false, name: (e && e.name) || '', error: (e && e.message) || String(e) })
  }
}
`

class OpfsResumeStore {
  constructor(env) {
    const g = globalThis
    const e = env || {}
    this._indexedDB = e.indexedDB || g.indexedDB || null
    this._storage = e.storage || (g.navigator && g.navigator.storage) || null
    this._Worker = e.Worker || g.Worker || null
    this._Blob = e.Blob || g.Blob || null
    this._URL = e.URL || g.URL || null
    this._dbPromise = null
    this._dirPromise = null
    this._worker = null
    this._workerUrl = ''
    this._seq = 0
    this._pending = new Map()
  }

  async available() {
    if (
      !this._indexedDB ||
      !this._storage ||
      typeof this._storage.getDirectory !== 'function' ||
      !this._Worker ||
      !this._Blob ||
      !this._URL ||
      typeof this._URL.createObjectURL !== 'function'
    ) {
      return false
    }
    try {
      await this._db()
      this._ensureWorker()
      await this._call('ping')
      return true
    } catch {
      this.close()
      return false
    }
  }

  _db() {
    if (!this._dbPromise) {
      this._dbPromise = new Promise((resolve, reject) => {
        let req
        try {
          req = this._indexedDB.open(DB_NAME, 1)
        } catch (e) {
          reject(e)
          return
        }
        req.onupgradeneeded = () => {
          const db = req.result
          if (db && !db.objectStoreNames.contains(STORE_NAME)) db.createObjectStore(STORE_NAME, { keyPath: 'id' })
        }
        req.onsuccess = () => resolve(req.result)
        req.onerror = () => reject(req.error || new Error('indexedDB open failed'))
        req.onblocked = () => reject(new Error('indexedDB open blocked'))
      })
    }
    return this._dbPromise
  }

  async _tx(mode, fn) {
    const db = await this._db()
    return await new Promise((resolve, reject) => {
      let req
      let tx
      try {
        tx = db.transaction(STORE_NAME, mode)
        req = fn(tx.objectStore(STORE_NAME))
      } catch (e) {
        reject(e)
        return
      }
      let result
      req.onsuccess = () => {
        result = req.result
      }
      tx.oncomplete = () => resolve(result)
      tx.onerror = () => reject(tx.error || req.error || new Error('indexedDB transaction failed'))
      tx.onabort = () => reject(tx.error || new Error('indexedDB transaction aborted'))
    })
  }

  async getTask(id) {
    const v = await this._tx('readonly', (s) => s.get(id))
    return v || null
  }

  async putTask(task) {
    await this._tx('readwrite', (s) => s.put({ ...task }))
  }

  async deleteTask(id) {
    await this._tx('readwrite', (s) => s.delete(id))
  }

  async listTasks(inviteKey) {
    const all = (await this._tx('readonly', (s) => s.getAll())) || []
    return all
      .filter((t) => t && (!inviteKey || t.inviteKey === inviteKey))
      .sort((a, b) => (b.updatedAt || 0) - (a.updatedAt || 0))
  }

  _ensureWorker() {
    if (this._worker) return this._worker
    if (!this._Worker || !this._Blob || !this._URL || typeof this._URL.createObjectURL !== 'function') {
      throw new SdkError(ERR.UNSUPPORTED_SAVE, 'OPFS worker unavailable')
    }
    const blob = new this._Blob([OPFS_WORKER_SRC], { type: 'text/javascript' })
    this._workerUrl = this._URL.createObjectURL(blob)
    const worker = new this._Worker(this._workerUrl)
    worker.onmessage = (ev) => {
      const msg = ev.data || {}
      const p = this._pending.get(msg.id)
      if (!p) return
      this._pending.delete(msg.id)
      if (msg.ok) {
        p.resolve(msg.value)
      } else {
        const err = new Error(msg.error || 'OPFS worker error')
        if (msg.name) err.name = msg.name
        p.reject(err)
      }
    }
    worker.onerror = (ev) => {
      const err = new Error((ev && ev.message) || 'OPFS worker error')
      for (const p of this._pending.values()) p.reject(err)
      this._pending.clear()
    }
    this._worker = worker
    return worker
  }

  _call(op, payload = {}, transfer = []) {
    const worker = this._ensureWorker()
    const id = ++this._seq
    return new Promise((resolve, reject) => {
      this._pending.set(id, { resolve, reject })
      try {
        worker.postMessage({ id, op, ...payload }, transfer)
      } catch (e) {
        this._pending.delete(id)
        reject(e)
      }
    })
  }

  _dir() {
    if (!this._dirPromise) {
      this._dirPromise = (async () => {
        const root = await this._storage.getDirectory()
        return root.getDirectoryHandle(DIR_NAME, { create: true })
      })()
    }
    return this._dirPromise
  }

  async partSize(name) {
    const v = await this._call('size', { name })
    return typeof v === 'number' ? v : -1
  }

  async openPart(name, done, opts = {}) {
    await this._call('open', { name, done: Number(done) || 0, reset: Boolean(opts.reset) })
  }

  async writePart(name, at, bytes) {
    const view = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes)
    const ab = view.buffer.slice(view.byteOffset, view.byteOffset + view.byteLength)
    await this._call('write', { name, at, data: ab }, [ab])
  }

  async closePart(name) {
    await this._call('close', { name })
  }

  async removePart(name) {
    await this._call('remove', { name })
  }

  async getFile(name) {
    await this.closePart(name)
    const dir = await this._dir()
    const fh = await dir.getFileHandle(name)
    return await fh.getFile()
  }

  async sha256Part(name) {
    const file = await this.getFile(name)
    const hash = new Sha256()
    for (let off = 0; off < file.size; off += COPY_CHUNK) {
      const buf = new Uint8Array(await file.slice(off, Math.min(file.size, off + COPY_CHUNK)).arrayBuffer())
      if (buf.length) hash.update(buf)
    }
    return hash.digestHex()
  }

  close() {
    const err = new Error('resume store closed')
    for (const p of this._pending.values()) p.reject(err)
    this._pending.clear()
    const worker = this._worker
    this._worker = null
    if (worker) {
      try {
        worker.terminate()
      } catch {}
    }
    if (this._workerUrl && this._URL && typeof this._URL.revokeObjectURL === 'function') {
      try {
        this._URL.revokeObjectURL(this._workerUrl)
      } catch {}
    }
    this._workerUrl = ''
    this._dbPromise = null
    this._dirPromise = null
  }
}

/** createResumeStore(env) -> resume store 或 null（env.resumeStore 供测试注入）。 */
export function createResumeStore(env) {
  if (env && Object.prototype.hasOwnProperty.call(env, 'resumeStore')) return env.resumeStore || null
  const g = globalThis
  const storage = (env && env.storage) || (g.navigator && g.navigator.storage) || null
  const idb = (env && env.indexedDB) || g.indexedDB || null
  const worker = (env && env.Worker) || g.Worker || null
  const blob = (env && env.Blob) || g.Blob || null
  const url = (env && env.URL) || g.URL || null
  if (!storage || typeof storage.getDirectory !== 'function' || !idb || !worker || !blob || !url) return null
  if (typeof url.createObjectURL !== 'function' || typeof url.revokeObjectURL !== 'function') return null
  return new OpfsResumeStore(env)
}

/**
 * stageToPart: 把 body 的字节顺序写入 OPFS `.part`，每写一段后持久化元数据 checkpoint。
 * 完成时重新从 `.part` 读整文件 sha256；不符会清理临时文件并抛 ERR_SHA_MISMATCH。
 */
export async function stageToPart(opts = {}) {
  const { body, total, sha, store, partName, startDone = 0, onProgress } = opts
  if (!body || typeof body.read !== 'function') throw new SdkError(ERR.PROTOCOL, 'stageToPart: body reader required')
  if (!Number.isFinite(total) || total < 0) throw new SdkError(ERR.PROTOCOL, 'stageToPart: invalid total')
  const expected = String(sha || '').toLowerCase()
  if (!/^[0-9a-f]{64}$/.test(expected)) throw new SdkError(ERR.PROTOCOL, 'stageToPart: expected sha256 required')
  let task = { ...opts.task }
  let done = Number(startDone) || 0
  let lastReport = 0
  const report = (phase) => {
    if (typeof onProgress !== 'function') return
    const now = Date.now()
    if (phase === 'download' && done !== total && now - lastReport < 60) return
    lastReport = now
    try {
      onProgress({ phase, done, total })
    } catch {}
  }
  report('download')
  for (;;) {
    const piece = await body.read()
    if (piece === null || piece === undefined) break
    if (!piece.length) continue
    if (!(piece instanceof Uint8Array)) throw new SdkError(ERR.PROTOCOL, 'stageToPart: body must return Uint8Array')
    if (done + piece.length > total) throw new SdkError(ERR.PROTOCOL, `stageToPart: received ${done + piece.length} > ${total} bytes`)
    await store.writePart(partName, done, piece)
    done += piece.length
    task = { ...task, done, state: 'downloading', updatedAt: Date.now() }
    await store.putTask(task)
    report('download')
  }
  if (done !== total) {
    throw new SdkError(ERR.SHA_MISMATCH, `staged save size mismatch: got ${done}, want ${total}`)
  }
  const got = await store.sha256Part(partName)
  if (got !== expected) {
    try {
      await store.removePart(partName)
    } catch {}
    try {
      await store.deleteTask(task.id)
    } catch {}
    throw new SdkError(ERR.SHA_MISMATCH, `staged save sha256 mismatch: got ${got}, want ${expected}`)
  }
  task = { ...task, done, state: 'complete', updatedAt: Date.now() }
  await store.putTask(task)
  report('download')
  return task
}

/**
 * exportStaged: 把已校验完成的 OPFS `.part` 导出到用户文件（FSA 流式拷贝，或 Blob 下载回退）。
 * 导出成功后才删除 OPFS 临时文件与 IndexedDB 元数据；用户取消保存选择器会保留临时文件。
 */
export async function exportStaged(opts = {}) {
  const { store, task, env, onProgress } = opts
  if (!store || !task) throw new SdkError(ERR.PROTOCOL, 'exportStaged: store and task required')
  const e = env || {}
  const total = Number(task.size) || 0
  const fileName = String(task.name || 'download')
  const file = await store.getFile(task.partName)
  if (Number(file.size) !== total) {
    throw new SdkError(ERR.SHA_MISMATCH, `staged file size changed: got ${file.size}, want ${total}`)
  }
  const cleanup = async () => {
    try {
      await store.removePart(task.partName)
    } catch {}
    try {
      await store.deleteTask(task.id)
    } catch {}
  }
  const report = (phase, done) => {
    if (typeof onProgress !== 'function') return
    try {
      onProgress({ phase, done, total })
    } catch {}
  }

  if (typeof e.showSaveFilePicker === 'function') {
    const handle = await e.showSaveFilePicker({ suggestedName: fileName })
    const writable = await handle.createWritable()
    let closed = false
    let done = 0
    try {
      for (let off = 0; off < file.size; off += COPY_CHUNK) {
        const chunk = new Uint8Array(await file.slice(off, Math.min(file.size, off + COPY_CHUNK)).arrayBuffer())
        if (!chunk.length) continue
        await writable.write(chunk)
        done += chunk.length
        report('export', done)
      }
      if (done !== total) throw new SdkError(ERR.SHA_MISMATCH, `export size mismatch: got ${done}, want ${total}`)
      await writable.close()
      closed = true
      await cleanup()
      report('saved', done)
      return { bytes: done, shaOk: true, name: fileName, via: 'fsa' }
    } catch (err) {
      if (!closed) {
        try {
          await writable.abort()
        } catch {}
      }
      throw err
    }
  }

  const BlobCtor = e.Blob || globalThis.Blob
  const URLImpl = e.URL || globalThis.URL
  const doc = e.document || globalThis.document
  if (
    typeof BlobCtor !== 'function' ||
    !URLImpl ||
    typeof URLImpl.createObjectURL !== 'function' ||
    !doc ||
    typeof doc.createElement !== 'function'
  ) {
    throw new SdkError(ERR.UNSUPPORTED_SAVE, 'no way to export staged file: showSaveFilePicker/Blob unavailable')
  }
  const blob = typeof file.slice === 'function' && typeof file.size === 'number' ? file : new BlobCtor([file])
  const url = URLImpl.createObjectURL(blob)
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
  await cleanup()
  const revoke = () => {
    try {
      URLImpl.revokeObjectURL(url)
    } catch {}
  }
  if (typeof e.setTimeout === 'function') e.setTimeout(revoke, 1000)
  else revoke()
  report('saved', total)
  return { bytes: total, shaOk: true, name: fileName, via: 'blob', downloaded: true }
}