// resume.js — P1b：刷新 / 重开页面后续传（路线 A：OPFS .part + IndexedDB 元数据）。
//
// 数据流：
//   1. 每个下载任务在 IndexedDB 保存一条元数据（inviteKey/collection/path/sha/size/
//      chunkSize/chunkCount/bitmap/done/nextIndex/partName/updatedAt ...）。
//   2. 已收到的字节写入 OPFS 下的 p2pdrive-parts/<partName>；块模式每完成一块就
//      flush 并更新位图，blob 模式按字节偏移 + 节流更新 done。
//   3. 刷新后 Client.save() 发现同 invite + 同 path + 同 sha/size 的未完成任务，
//      校验并重算已有前缀的 SHA-256，从下一块 / 下一偏移继续写；整文件 sha 通过后
//      再用 saveStream 流式拷贝到用户目标文件（无 FSA 时沿用 Blob 回退），最后删除
//      OPFS 临时文件与元数据。
//   4. 网络失败 / 重连失败保留 .part 与元数据，供下次续传；用户取消、条目变化、
//      最终校验失败会清理临时文件。
import { SdkError, ERR } from './errors.js'
import { Sha256 } from './sha256.js'
import { saveStream } from './save.js'

const RESUME_DB = 'p2pdrive-resume'
const RESUME_STORE = 'downloads'
const RESUME_DB_VERSION = 1
const PART_DIR = 'p2pdrive-parts'
const IO_CHUNK = 1 << 20
const BLOB_CHECKPOINT_BYTES = 256 * 1024

const RESUME_WORKER_SRC = `
let access = null;
let dirHandle = null;
let fileHandle = null;
self.onmessage = async (ev) => {
  const msg = ev.data || {};
  const id = msg.id;
  try {
    let result = null;
    if (msg.op === 'open') {
      const root = await navigator.storage.getDirectory();
      dirHandle = await root.getDirectoryHandle(${JSON.stringify(PART_DIR)}, { create: true });
      fileHandle = await dirHandle.getFileHandle(msg.name, { create: true });
      access = await fileHandle.createSyncAccessHandle();
      result = { size: access.getSize() };
    } else if (msg.op === 'write') {
      const bytes = msg.bytes instanceof Uint8Array ? msg.bytes : new Uint8Array(msg.bytes);
      let off = 0;
      while (off < bytes.length) {
        const n = access.write(off === 0 ? bytes : bytes.subarray(off), { at: msg.at + off });
        if (!(n > 0)) throw new Error('OPFS short write');
        off += n;
      }
      access.flush();
      result = { written: off, size: access.getSize() };
    } else if (msg.op === 'read') {
      const buf = new Uint8Array(Math.max(0, msg.length | 0));
      const n = access.read(buf, { at: msg.at });
      const out = n === buf.length ? buf : buf.slice(0, n);
      self.postMessage({ id, ok: true, result: { bytes: out } }, [out.buffer]);
      return;
    } else if (msg.op === 'truncate') {
      access.truncate(msg.size);
      access.flush();
      result = { size: access.getSize() };
    } else if (msg.op === 'size') {
      result = { size: access.getSize() };
    } else if (msg.op === 'close') {
      if (access) {
        try { access.flush(); } catch (e) {}
        try { access.close(); } catch (e) {}
        access = null;
      }
      result = null;
    } else {
      throw new Error('unknown op: ' + msg.op);
    }
    self.postMessage({ id, ok: true, result });
  } catch (err) {
    self.postMessage({ id, ok: false, error: { name: err && err.name, message: String((err && err.message) || err) } });
  }
};
`

function pick(obj, key, fallback) {
  return obj && obj[key] !== undefined ? obj[key] : fallback
}

/** resumeEnv(env) — 合并下载/续传所需的浏览器全局；显式传入的 null 会保留（测试可禁用能力）。 */
export function resumeEnv(env) {
  const e = env || {}
  const g = globalThis
  const hasPicker = typeof g.showSaveFilePicker === 'function'
  return {
    ...e,
    showSaveFilePicker: pick(e, 'showSaveFilePicker', hasPicker ? g.showSaveFilePicker.bind(g) : null),
    indexedDB: pick(e, 'indexedDB', g.indexedDB || null),
    storage: pick(e, 'storage', (g.navigator && g.navigator.storage) || null),
    Worker: pick(e, 'Worker', typeof g.Worker === 'function' ? g.Worker : null),
    Blob: pick(e, 'Blob', g.Blob || null),
    URL: pick(e, 'URL', g.URL || null),
    document: pick(e, 'document', g.document || null),
    setTimeout: pick(e, 'setTimeout', typeof g.setTimeout === 'function' ? (fn, ms) => g.setTimeout(fn, ms) : null),
  }
}

/** 是否具备 P1b 持久化续传能力（OPFS + IndexedDB/注入 store）。 */
export function canUsePersistentResume(envInput) {
  const env = resumeEnv(envInput)
  if (!env.storage || typeof env.storage.getDirectory !== 'function') return false
  return Boolean(env.resumeStore || (env.indexedDB && typeof env.indexedDB.open === 'function'))
}

/** 由解析后的 invite 生成稳定、不可逆的 inviteKey（不把 token 明文写进 IndexedDB）。 */
export function inviteKeyFor(invite) {
  const inv = invite || {}
  const raw = JSON.stringify({
    nodeId: String(inv.nodeId || ''),
    signal: String(inv.signal || ''),
    token: String(inv.token || ''),
  })
  const bytes = typeof TextEncoder === 'function'
    ? new TextEncoder().encode(raw)
    : Uint8Array.from(Array.from(raw, (ch) => ch.charCodeAt(0) & 0xff))
  return new Sha256().update(bytes).digestHex()
}

export function resumeTaskId(inviteKey, collection, path) {
  return `${String(inviteKey || '')}:${String(collection || '')}/${String(path || '')}`
}

export function resumePartName(taskId) {
  const raw = String(taskId || '')
  const bytes = typeof TextEncoder === 'function'
    ? new TextEncoder().encode(raw)
    : Uint8Array.from(Array.from(raw, (ch) => ch.charCodeAt(0) & 0xff))
  return `p-${new Sha256().update(bytes).digestHex().slice(0, 40)}.part`
}

export function resumeBitmapNew(chunkCount) {
  const n = Math.max(0, Math.floor(Number(chunkCount) || 0))
  return new Uint8Array(Math.ceil(n / 8))
}

export function resumeBitmapGet(bitmap, idx) {
  if (!(bitmap instanceof Uint8Array) || idx < 0 || idx >= bitmap.length * 8) return false
  return (bitmap[idx >> 3] & (1 << (idx & 7))) !== 0
}

export function resumeBitmapSet(bitmap, idx) {
  if (!(bitmap instanceof Uint8Array) || idx < 0 || idx >= bitmap.length * 8) return false
  bitmap[idx >> 3] |= 1 << (idx & 7)
  return true
}

export function resumeBitmapPrefix(bitmap, chunkCount) {
  let i = 0
  const max = Math.max(0, Math.floor(Number(chunkCount) || 0))
  while (i < max && resumeBitmapGet(bitmap, i)) i += 1
  return i
}

function normalizeBitmap(raw, chunkCount) {
  const size = Math.ceil(Math.max(0, Math.floor(Number(chunkCount) || 0)) / 8)
  if (!size) return new Uint8Array(0)
  let bytes = null
  if (raw instanceof Uint8Array) bytes = raw
  else if (raw instanceof ArrayBuffer) bytes = new Uint8Array(raw)
  else if (raw && raw.buffer instanceof ArrayBuffer) bytes = new Uint8Array(raw.buffer, raw.byteOffset || 0, raw.byteLength || 0)
  else if (Array.isArray(raw)) bytes = Uint8Array.from(raw)
  if (!bytes) return null
  if (bytes.length === size) return new Uint8Array(bytes)
  const out = new Uint8Array(size)
  out.set(bytes.subarray(0, size))
  return out
}

// ---- IndexedDB metadata store ----

const dbCache = new WeakMap()

function openResumeDb(env) {
  const idb = env.indexedDB
  if (!idb || typeof idb.open !== 'function') return Promise.resolve(null)
  let p = dbCache.get(idb)
  if (p) return p
  p = new Promise((resolve, reject) => {
    let req
    try {
      req = idb.open(RESUME_DB, RESUME_DB_VERSION)
    } catch (err) {
      reject(err)
      return
    }
    req.onupgradeneeded = () => {
      const db = req.result
      if (!db.objectStoreNames || !db.objectStoreNames.contains(RESUME_STORE)) {
        db.createObjectStore(RESUME_STORE, { keyPath: 'id' })
      }
    }
    req.onsuccess = () => resolve(req.result)
    req.onerror = () => reject(req.error || new Error('resume: indexedDB open failed'))
    req.onblocked = () => reject(new Error('resume: indexedDB blocked'))
  })
  const cached = p.catch((err) => {
    if (dbCache.get(idb) === cached) dbCache.delete(idb)
    throw err
  })
  dbCache.set(idb, cached)
  return cached
}

async function storeGet(env, id) {
  if (env.resumeStore && typeof env.resumeStore.get === 'function') {
    return (await env.resumeStore.get(id)) || null
  }
  const db = await openResumeDb(env)
  if (!db) return null
  return new Promise((resolve, reject) => {
    let result = null
    const tx = db.transaction(RESUME_STORE, 'readonly')
    const req = tx.objectStore(RESUME_STORE).get(id)
    req.onsuccess = () => { result = req.result || null }
    req.onerror = () => reject(req.error || new Error('resume: get failed'))
    tx.oncomplete = () => resolve(result)
    tx.onerror = () => reject(tx.error || new Error('resume: get tx failed'))
    tx.onabort = () => reject(tx.error || new Error('resume: get tx aborted'))
  })
}

async function storePut(env, record) {
  if (env.resumeStore && typeof env.resumeStore.put === 'function') {
    await env.resumeStore.put(record)
    return
  }
  const db = await openResumeDb(env)
  if (!db) throw new Error('resume: indexedDB unavailable')
  await new Promise((resolve, reject) => {
    const tx = db.transaction(RESUME_STORE, 'readwrite')
    tx.objectStore(RESUME_STORE).put(record)
    tx.oncomplete = () => resolve()
    tx.onerror = () => reject(tx.error || new Error('resume: put tx failed'))
    tx.onabort = () => reject(tx.error || new Error('resume: put tx aborted'))
  })
}

async function storeDelete(env, id) {
  if (env.resumeStore && typeof env.resumeStore.delete === 'function') {
    await env.resumeStore.delete(id)
    return
  }
  const db = await openResumeDb(env)
  if (!db) return
  await new Promise((resolve, reject) => {
    const tx = db.transaction(RESUME_STORE, 'readwrite')
    tx.objectStore(RESUME_STORE).delete(id)
    tx.oncomplete = () => resolve()
    tx.onerror = () => reject(tx.error || new Error('resume: delete tx failed'))
    tx.onabort = () => reject(tx.error || new Error('resume: delete tx aborted'))
  })
}

async function storeList(env) {
  if (env.resumeStore && typeof env.resumeStore.list === 'function') {
    const list = await env.resumeStore.list()
    return Array.isArray(list) ? list : []
  }
  const db = await openResumeDb(env)
  if (!db) return []
  return new Promise((resolve, reject) => {
    let out = []
    const tx = db.transaction(RESUME_STORE, 'readonly')
    const store = tx.objectStore(RESUME_STORE)
    if (typeof store.getAll === 'function') {
      const req = store.getAll()
      req.onsuccess = () => { out = Array.isArray(req.result) ? req.result : [] }
      req.onerror = () => reject(req.error || new Error('resume: list failed'))
    } else {
      const req = store.openCursor()
      req.onsuccess = () => {
        const cur = req.result
        if (cur) {
          out.push(cur.value)
          cur.continue()
        }
      }
      req.onerror = () => reject(req.error || new Error('resume: cursor failed'))
    }
    tx.oncomplete = () => resolve(out)
    tx.onerror = () => reject(tx.error || new Error('resume: list tx failed'))
    tx.onabort = () => reject(tx.error || new Error('resume: list tx aborted'))
  })
}

/** listResumeTasks(env, inviteKey) — 列出该 invite 的未完成（或待导出）任务，最近更新在前。 */
export async function listResumeTasks(envInput, inviteKey) {
  const env = resumeEnv(envInput)
  if (!canUsePersistentResume(env)) return []
  let list = []
  try {
    list = await storeList(env)
  } catch {
    return []
  }
  return list
    .filter((r) => r && r.strategy === 'opfs' && r.id && (!inviteKey || r.inviteKey === inviteKey))
    .sort((a, b) => (Number(b.updatedAt) || 0) - (Number(a.updatedAt) || 0))
}

/** discardResumeTask(env, task) — 删除 OPFS .part 与 IndexedDB 记录（手动清理 / 终态清理）。 */
export async function discardResumeTask(envInput, task) {
  const env = resumeEnv(envInput)
  if (!task || !task.id) return
  const partName = task.partName || resumePartName(task.id)
  let firstErr = null
  try {
    await OpfsPart.remove(env, partName)
  } catch (err) {
    firstErr = err
  }
  try {
    await storeDelete(env, task.id)
  } catch (err) {
    if (!firstErr) firstErr = err
  }
  if (firstErr) throw firstErr
}

// ---- OPFS .part storage (Worker sync access handle, main-thread createWritable fallback) ----

class OpfsPart {
  constructor(env, name) {
    this.env = env
    this.name = name
    this.worker = null
    this.workerUrl = ''
    this.pending = new Map()
    this.nextId = 1
    this.dir = null
    this.fileHandle = null
    this.usingWorker = false
    this.closed = false
  }

  async open() {
    if (this.closed) throw new Error('OPFS part is closed')
    if (this.env.Worker && this.env.Blob && this.env.URL && typeof this.env.URL.createObjectURL === 'function') {
      try {
        await this._openWorker()
        return
      } catch {
        this._terminateWorker()
      }
    }
    await this._openMain()
  }

  async _openWorker() {
    const blob = new this.env.Blob([RESUME_WORKER_SRC], { type: 'application/javascript' })
    const url = this.env.URL.createObjectURL(blob)
    this.workerUrl = url
    let worker
    try {
      worker = new this.env.Worker(url)
    } catch (err) {
      this._revokeWorkerUrl()
      throw err
    }
    this.worker = worker
    this.usingWorker = true
    worker.onmessage = (ev) => {
      const msg = ev && ev.data
      if (!msg || typeof msg.id !== 'number') return
      const pending = this.pending.get(msg.id)
      if (!pending) return
      this.pending.delete(msg.id)
      if (msg.ok) pending.resolve(msg.result)
      else {
        const err = new Error((msg.error && msg.error.message) || 'OPFS worker error')
        if (msg.error && msg.error.name) err.name = msg.error.name
        pending.reject(err)
      }
    }
    worker.onerror = (ev) => {
      const err = new Error((ev && ev.message) || 'OPFS worker failed')
      err.name = 'OPFSWorkerError'
      for (const p of this.pending.values()) p.reject(err)
      this.pending.clear()
    }
    await this._workerCall('open', { name: this.name })
  }

  _revokeWorkerUrl() {
    const url = this.workerUrl
    this.workerUrl = ''
    if (url) {
      try { this.env.URL.revokeObjectURL(url) } catch {}
    }
  }

  _terminateWorker() {
    const w = this.worker
    this.worker = null
    this.usingWorker = false
    if (w) {
      try { w.terminate() } catch {}
    }
    this._revokeWorkerUrl()
    const err = new SdkError(ERR.RESUME, 'OPFS worker closed')
    for (const p of this.pending.values()) p.reject(err)
    this.pending.clear()
  }

  async _openMain() {
    if (!this.env.storage || typeof this.env.storage.getDirectory !== 'function') {
      throw new Error('OPFS unavailable')
    }
    const root = await this.env.storage.getDirectory()
    this.dir = await root.getDirectoryHandle(PART_DIR, { create: true })
    this.fileHandle = await this.dir.getFileHandle(this.name, { create: true })
    // Validate that file handle exposes at least one writable path.
    if (typeof this.fileHandle.createWritable !== 'function') throw new Error('OPFS file handle not writable')
  }

  _workerCall(op, args) {
    const worker = this.worker
    if (!worker) return Promise.reject(new SdkError(ERR.RESUME, 'OPFS worker unavailable'))
    return new Promise((resolve, reject) => {
      const id = this.nextId++
      this.pending.set(id, { resolve, reject })
      try {
        worker.postMessage({ id, op, ...(args || {}) })
      } catch (err) {
        this.pending.delete(id)
        reject(err)
      }
    })
  }

  async size() {
    if (this.usingWorker) {
      const res = await this._workerCall('size', {})
      return Number(res && res.size) || 0
    }
    const file = await this.fileHandle.getFile()
    return Number(file && file.size) || 0
  }

  async writeAt(at, bytes) {
    if (!bytes || !bytes.length) return 0
    if (this.usingWorker) {
      const res = await this._workerCall('write', { at, bytes })
      return Number(res && res.written) || bytes.length
    }
    const writable = await this.fileHandle.createWritable({ keepExistingData: true })
    let closed = false
    try {
      if (typeof writable.seek === 'function') {
        await writable.seek(at)
        await writable.write(bytes)
      } else {
        await writable.write({ type: 'write', position: at, data: bytes })
      }
      await writable.close()
      closed = true
      return bytes.length
    } catch (err) {
      if (!closed && typeof writable.abort === 'function') {
        try { await writable.abort() } catch {}
      }
      throw err
    }
  }

  async readRange(at, length) {
    const want = Math.max(0, Math.floor(Number(length) || 0))
    if (!want) return new Uint8Array(0)
    if (this.usingWorker) {
      const res = await this._workerCall('read', { at, length: want })
      const bytes = res && res.bytes
      if (!bytes) return new Uint8Array(0)
      return bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes)
    }
    const file = await this.fileHandle.getFile()
    if (at >= file.size) return new Uint8Array(0)
    const end = Math.min(file.size, at + want)
    const part = file.slice ? file.slice(at, end) : null
    if (!part) throw new Error('OPFS file slice unavailable')
    const ab = await part.arrayBuffer()
    return new Uint8Array(ab)
  }

  async truncate(size) {
    const n = Math.max(0, Math.floor(Number(size) || 0))
    if (this.usingWorker) {
      await this._workerCall('truncate', { size: n })
      return
    }
    const writable = await this.fileHandle.createWritable({ keepExistingData: true })
    let closed = false
    try {
      if (typeof writable.truncate !== 'function') throw new Error('OPFS truncate unavailable')
      await writable.truncate(n)
      await writable.close()
      closed = true
    } catch (err) {
      if (!closed && typeof writable.abort === 'function') {
        try { await writable.abort() } catch {}
      }
      throw err
    }
  }

  async close() {
    if (this.closed) return
    this.closed = true
    if (this.usingWorker) {
      try { await this._workerCall('close', {}) } catch {}
      this._terminateWorker()
    } else {
      this.dir = null
      this.fileHandle = null
    }
  }

  static async remove(env, name) {
    if (!env.storage || typeof env.storage.getDirectory !== 'function') return
    const root = await env.storage.getDirectory()
    let dir
    try {
      dir = await root.getDirectoryHandle(PART_DIR, { create: false })
    } catch (err) {
      if (err && err.name === 'NotFoundError') return
      throw err
    }
    try {
      await dir.removeEntry(name)
    } catch (err) {
      if (!err || err.name !== 'NotFoundError') throw err
    }
  }
}

// ---- helpers ----

function wrapQuotaError(err) {
  if (err && (err.name === 'QuotaExceededError' || /quota/i.test(String(err.message || '')))) {
    return new SdkError(ERR.QUOTA, 'browser storage quota exceeded while saving resume part', { cause: err })
  }
  return err
}

function resetError() {
  const err = new Error('resume part is missing or corrupted')
  err.reset = true
  return err
}

function makePartBody(part, size) {
  let off = 0
  return {
    read: async () => {
      if (off >= size) return null
      const want = Math.min(IO_CHUNK, size - off)
      const bytes = await part.readRange(off, want)
      if (!bytes || bytes.length !== want) {
        throw new SdkError(ERR.TRUNCATED, `resume part truncated at ${off + (bytes ? bytes.length : 0)}/${size}`)
      }
      off += want
      return bytes
    },
  }
}

async function hashExistingChunks(part, manifest, count, expectedDone) {
  const hash = new Sha256()
  let off = 0
  for (let i = 0; i < count; i += 1) {
    const ch = manifest && Array.isArray(manifest.chunks) ? manifest.chunks[i] : null
    if (!ch || Number(ch.off) !== off || !(ch.n > 0)) throw resetError()
    const bytes = await part.readRange(ch.off, ch.n)
    if (!bytes || bytes.length !== ch.n) throw resetError()
    const got = new Sha256().update(bytes).digestHex()
    if (String(ch.sha || '').toLowerCase() !== got) throw resetError()
    hash.update(bytes)
    off += ch.n
  }
  if (off !== expectedDone) throw resetError()
  return hash
}

async function hashExistingPrefix(part, len) {
  const hash = new Sha256()
  let off = 0
  while (off < len) {
    const want = Math.min(IO_CHUNK, len - off)
    const bytes = await part.readRange(off, want)
    if (!bytes || bytes.length !== want) throw resetError()
    hash.update(bytes)
    off += bytes.length
  }
  return hash
}

function viaFor(mode, manifest) {
  if (mode === 'chunk' && manifest) {
    return { mode: 'chunk', chunkCount: manifest.chunkCount, chunkSize: manifest.chunkSize }
  }
  return { mode: mode || 'blob' }
}

/**
 * saveWithOpfsResume(opts) — 路线 A 保存入口；由 Client.save() 调用。
 * opts: {
 *   env, inviteKey, collection, entry:{path,sha,size}, name, meta, onProgress,
 *   openBody({off,startIndex,manifest?}) -> {body,mode,manifest},
 *   makeResumable(body, mode, manifest, start) -> {read(), close(), checkpoint?()}
 * }
 * 若当前环境无法建立持久化记录，抛 SdkError(..., {fallback:true})，Client 会回退经典 saveStream。
 */
export async function saveWithOpfsResume(opts = {}) {
  const env = resumeEnv(opts.env)
  const entry = opts.entry || {}
  const sha = String(entry.sha || '').toLowerCase()
  const size = Number(entry.size) || 0
  const collection = String(opts.collection || '')
  const path = String(entry.path || opts.path || '')
  const name = String(opts.name || path || 'download')
  const inviteKey = String(opts.inviteKey || '')
  const id = resumeTaskId(inviteKey, collection, path)
  const defaultPartName = resumePartName(id)
  const meta = opts.meta || { path: `${collection}/${path}`, name, sha, size }
  const onProgress = typeof opts.onProgress === 'function' ? opts.onProgress : () => {}
  if (typeof opts.openBody !== 'function' || typeof opts.makeResumable !== 'function') {
    throw new SdkError(ERR.PROTOCOL, 'saveWithOpfsResume: openBody/makeResumable callbacks required')
  }
  if (!canUsePersistentResume(env)) {
    throw new SdkError(ERR.RESUME, 'persistent resume unavailable', { fallback: true })
  }

  let rec = null
  try {
    rec = await storeGet(env, id)
  } catch (err) {
    throw new SdkError(ERR.RESUME, `indexedDB read failed: ${err && err.message ? err.message : err}`, { fallback: true })
  }
  if (rec && (rec.inviteKey !== inviteKey || rec.collection !== collection || rec.path !== path || rec.sha !== sha || rec.size !== size || rec.strategy !== 'opfs')) {
    try { await discardResumeTask(env, rec) } catch {}
    rec = null
  }

  let partName = rec && typeof rec.partName === 'string' && rec.partName ? rec.partName : defaultPartName
  let part = new OpfsPart(env, partName)
  try {
    await part.open()
  } catch (err) {
    throw new SdkError(ERR.RESUME, `OPFS unavailable: ${err && err.message ? err.message : err}`, { fallback: true })
  }
  let partClosed = false

  const closePart = async () => {
    if (part && !partClosed) {
      partClosed = true
      try { await part.close() } catch {}
    }
  }

  let body = null
  let resumable = null
  const closeReaders = () => {
    if (resumable) {
      try { resumable.close() } catch {}
      resumable = null
    }
    if (body) {
      try { body.close() } catch {}
      body = null
    }
  }

  let mode = ''
  let manifest = null
  let via = {}
  let hash = new Sha256()
  let done = 0
  let bitmap = new Uint8Array(0)
  let nextIndex = 0
  let resumed = false
  let finalVerifyFailed = false

  const report = (phase, extra) => {
    try {
      onProgress({ phase, ...meta, ...via, done, total: size, ...(extra || {}) })
    } catch {}
  }

  const resetStorage = async () => {
    closeReaders()
    await closePart()
    if (rec) {
      try { await discardResumeTask(env, rec) } catch {}
      rec = null
    } else {
      try { await OpfsPart.remove(env, partName) } catch {}
    }
    part = new OpfsPart(env, partName)
    partClosed = false
    try {
      await part.open()
    } catch (err) {
      throw new SdkError(ERR.RESUME, `OPFS unavailable: ${err && err.message ? err.message : err}`, { fallback: true })
    }
  }

  try {
    if (rec) {
      try {
        const partSize = await part.size()
        if (rec.mode === 'chunk') {
          let opened0 = await opts.openBody({ off: 0, startIndex: 0 })
          const man0 = opened0 && opened0.mode === 'chunk' ? opened0.manifest : null
          if (man0 && Number(rec.chunkSize) === man0.chunkSize && Number(rec.chunkCount) === man0.chunkCount && man0.chunkCount > 0) {
            try { opened0.body.close() } catch {}
            const count = man0.chunkCount
            let bm = normalizeBitmap(rec.bitmap, count)
            if (!bm) {
              bm = resumeBitmapNew(count)
              const pref = Math.max(0, Math.min(count, Math.floor(Number(rec.nextIndex) || 0)))
              for (let i = 0; i < pref; i += 1) resumeBitmapSet(bm, i)
            }
            const next = resumeBitmapPrefix(bm, count)
            const expectedDone = next >= count ? size : (Number(man0.chunks[next] && man0.chunks[next].off) || 0)
            if (expectedDone > size || partSize < expectedDone) throw resetError()
            if (partSize > expectedDone) await part.truncate(expectedDone)
            const h = await hashExistingChunks(part, man0, next, expectedDone)
            mode = 'chunk'
            manifest = man0
            via = viaFor(mode, manifest)
            hash = h
            done = expectedDone
            bitmap = bm
            nextIndex = next
            resumed = true
            if (next < count) {
              const opened = await opts.openBody({ off: 0, startIndex: next, manifest: man0 })
              body = opened.body
              mode = opened.mode || 'chunk'
              manifest = opened.manifest || man0
              via = viaFor(mode, manifest)
              resumable = opts.makeResumable(body, mode, manifest, { nextIndex: next, bytesRead: expectedDone })
            }
          } else {
            try { opened0.body.close() } catch {}
            // 服务端不再提供 chunk.v1 或分块参数变化：退化为 blob 偏移续传。
            const bdone = Math.max(0, Math.min(size, Math.floor(Number(rec.done) || 0)))
            if (partSize < bdone) throw resetError()
            if (partSize > bdone) await part.truncate(bdone)
            const h = await hashExistingPrefix(part, bdone)
            mode = 'blob'
            manifest = null
            via = viaFor(mode, null)
            hash = h
            done = bdone
            bitmap = resumeBitmapNew(0)
            nextIndex = 0
            resumed = true
            if (bdone < size) {
              const opened = await opts.openBody({ off: bdone })
              body = opened.body
              mode = opened.mode || 'blob'
              manifest = opened.manifest || null
              via = viaFor(mode, manifest)
              resumable = opts.makeResumable(body, mode, manifest, { nextIndex: 0, bytesRead: bdone })
            }
          }
        } else {
          const bdone = Math.max(0, Math.min(size, Math.floor(Number(rec.done) || 0)))
          if (partSize < bdone) throw resetError()
          if (partSize > bdone) await part.truncate(bdone)
          const h = await hashExistingPrefix(part, bdone)
          mode = 'blob'
          manifest = null
          via = viaFor(mode, null)
          hash = h
          done = bdone
          bitmap = resumeBitmapNew(0)
          nextIndex = 0
          resumed = true
          if (bdone < size) {
            const opened = await opts.openBody({ off: bdone })
            body = opened.body
            mode = opened.mode || 'blob'
            manifest = opened.manifest || null
            via = viaFor(mode, manifest)
            resumable = opts.makeResumable(body, mode, manifest, { nextIndex: 0, bytesRead: bdone })
          }
        }
      } catch (err) {
        if (err && err.reset === true) {
          await resetStorage()
          rec = null
        } else {
          throw err
        }
      }
    }

    if (!rec) {
      // 新任务（或旧 .part 损坏已清理）：从空文件开始。
      try { await part.truncate(0) } catch (err) {
        throw new SdkError(ERR.RESUME, `OPFS truncate failed: ${err && err.message ? err.message : err}`, { fallback: true })
      }
      let opened
      try {
        opened = await opts.openBody({ off: 0 })
      } catch (err) {
        try { await closePart(); await OpfsPart.remove(env, partName) } catch {}
        throw err
      }
      body = opened.body
      mode = opened.mode || 'blob'
      manifest = opened.manifest || null
      via = viaFor(mode, manifest)
      const count = mode === 'chunk' && manifest ? manifest.chunkCount : 0
      bitmap = resumeBitmapNew(count)
      nextIndex = 0
      done = 0
      hash = new Sha256()
      resumed = false
      rec = {
        id,
        inviteKey,
        collection,
        path,
        sha,
        size,
        name,
        mode,
        chunkSize: manifest && manifest.chunkSize ? manifest.chunkSize : 0,
        chunkCount: count,
        bitmap,
        nextIndex: 0,
        done: 0,
        partName,
        strategy: 'opfs',
        updatedAt: Date.now(),
      }
      try {
        await storePut(env, rec)
      } catch (err) {
        closeReaders()
        await closePart()
        try { await OpfsPart.remove(env, partName) } catch {}
        throw new SdkError(ERR.RESUME, `indexedDB write failed: ${err && err.message ? err.message : err}`, { fallback: true })
      }
      resumable = opts.makeResumable(body, mode, manifest, { nextIndex: 0, bytesRead: 0 })
    }

    rec.name = name
    rec.mode = mode
    rec.chunkSize = manifest && manifest.chunkSize ? manifest.chunkSize : 0
    rec.chunkCount = manifest && manifest.chunkCount ? manifest.chunkCount : 0
    rec.bitmap = bitmap
    rec.nextIndex = nextIndex
    rec.done = done
    rec.updatedAt = Date.now()
    try { await storePut(env, rec) } catch {}

    report('download', { resumed })

    let lastStoredDone = done
    let lastStoredAt = Date.now()
    if (resumable) {
      for (;;) {
        const piece = await resumable.read()
        if (piece === null || piece === undefined) break
        if (!piece.length) continue
        if (done + piece.length > size) {
          finalVerifyFailed = true
          throw new SdkError(ERR.SHA_MISMATCH, `download exceeds declared size: got >${size}`)
        }
        try {
          await part.writeAt(done, piece)
        } catch (err) {
          throw wrapQuotaError(err)
        }
        hash.update(piece)
        done += piece.length
        if (mode === 'chunk' && manifest) {
          const cp = typeof resumable.checkpoint === 'function' ? resumable.checkpoint() : null
          let idx = cp ? Number(cp.nextIndex) : 0
          if (!Number.isFinite(idx) || idx <= 0) {
            // 兜底：找到刚好在 done 结束的块。
            idx = 0
            for (let i = 0; i < manifest.chunks.length; i += 1) {
              const ch = manifest.chunks[i]
              if (ch && Number(ch.off) + Number(ch.n) === done) {
                idx = i + 1
                break
              }
            }
          }
          if (idx > 0) {
            resumeBitmapSet(bitmap, idx - 1)
            nextIndex = idx
          }
        }
        const now = Date.now()
        const shouldStore = mode === 'chunk' || done - lastStoredDone >= BLOB_CHECKPOINT_BYTES || done === size || now - lastStoredAt >= 250
        if (shouldStore) {
          rec.done = done
          rec.nextIndex = nextIndex
          rec.bitmap = bitmap
          rec.updatedAt = now
          try { await storePut(env, rec) } catch {}
          lastStoredDone = done
          lastStoredAt = now
        }
        report('download', { resumed })
      }
    }

    if (done !== size) {
      finalVerifyFailed = true
      throw new SdkError(ERR.SHA_MISMATCH, `size mismatch: got ${done}, want ${size}`)
    }
    const got = hash.digestHex()
    if (got !== sha) {
      finalVerifyFailed = true
      throw new SdkError(ERR.SHA_MISMATCH, `sha256 mismatch: got ${got} (${done} bytes), want ${sha} (${size} bytes)`)
    }

    rec.done = size
    rec.nextIndex = mode === 'chunk' && manifest ? manifest.chunkCount : 0
    rec.bitmap = bitmap
    rec.updatedAt = Date.now()
    try { await storePut(env, rec) } catch {}

    // 整文件校验通过后，把 OPFS .part 流式拷贝到用户选定的文件（无 FSA 时为 Blob 回退）。
    const exportBody = makePartBody(part, size)
    const res = await saveStream({
      body: exportBody,
      sha,
      size,
      name,
      env,
      onProgress: (p) => {
        if (p && p.phase === 'download') report('export', { done: p.done, total: p.total })
      },
    })
    await closePart()
    try { await discardResumeTask(env, rec) } catch {}
    report('done', { done: size, total: size, shaOk: true })
    return {
      bytes: res.bytes,
      shaOk: true,
      name,
      via: res.via,
      mode,
      ...(mode === 'chunk' && manifest ? { chunkCount: manifest.chunkCount, chunkSize: manifest.chunkSize } : {}),
    }
  } catch (err) {
    closeReaders()
    const cleanup = finalVerifyFailed || (err && (err.name === 'AbortError' || err.code === ERR.ENTRY_CHANGED))
    if (cleanup && rec) {
      await closePart()
      try { await discardResumeTask(env, rec) } catch {}
    } else if (rec && (done > (Number(rec.done) || 0) || nextIndex > (Number(rec.nextIndex) || 0))) {
      // 失败时把内存中已落盘到 .part 的最新进度写回记录（blob 模式平时会节流）。
      rec.done = done
      rec.nextIndex = nextIndex
      rec.bitmap = bitmap
      rec.updatedAt = Date.now()
      try { await storePut(env, rec) } catch {}
      await closePart()
    } else {
      await closePart()
    }
    throw err
  } finally {
    closeReaders()
    await closePart()
  }
}