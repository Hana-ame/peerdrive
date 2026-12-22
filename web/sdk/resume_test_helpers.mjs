// resume_test_helpers.mjs — 测试用内存 IndexedDB / OPFS / 保存目标，不依赖浏览器。
import { createHash } from 'node:crypto'

export function fakeIdb() {
  const data = new Map()
  const db = {
    _initialized: false,
    objectStoreNames: { contains: (name) => name === 'downloads' },
    createObjectStore() {},
    transaction() {
      const tx = { oncomplete: null, onerror: null, onabort: null, error: null }
      const finish = () => queueMicrotask(() => queueMicrotask(() => {
        if (!tx.error && typeof tx.oncomplete === 'function') tx.oncomplete()
      }))
      const request = (fn) => {
        const req = { onsuccess: null, onerror: null, result: undefined }
        queueMicrotask(() => {
          try {
            req.result = fn()
            if (typeof req.onsuccess === 'function') req.onsuccess()
          } catch (err) {
            tx.error = err
            if (typeof req.onerror === 'function') req.onerror()
            if (typeof tx.onerror === 'function') tx.onerror()
          }
        })
        return req
      }
      tx.objectStore = () => ({
        get: (id) => request(() => (data.has(id) ? structuredClone(data.get(id)) : undefined)),
        put: (value) => request(() => { data.set(value.id, structuredClone(value)); return value.id }),
        delete: (id) => request(() => { data.delete(id); return undefined }),
        getAll: () => request(() => Array.from(data.values()).map((v) => structuredClone(v))),
      })
      finish()
      return tx
    },
  }
  const indexedDB = {
    open() {
      const req = { result: db, onupgradeneeded: null, onsuccess: null, onerror: null, onblocked: null }
      queueMicrotask(() => {
        if (!db._initialized) {
          db._initialized = true
          if (typeof req.onupgradeneeded === 'function') req.onupgradeneeded()
        }
        if (typeof req.onsuccess === 'function') req.onsuccess()
      })
      return req
    },
  }
  return { indexedDB, data }
}

export function fakeOpfs() {
  const files = new Map()
  const notFound = (msg) => Object.assign(new Error(msg), { name: 'NotFoundError' })
  const fileHandle = (store, name) => ({
    async getFile() {
      const bytes = store.get(name) || new Uint8Array(0)
      return {
        size: bytes.length,
        slice(start = 0, end = bytes.length) {
          const part = bytes.slice(Math.max(0, start), Math.max(0, end))
          return { arrayBuffer: async () => part.buffer.slice(part.byteOffset, part.byteOffset + part.byteLength) }
        },
      }
    },
    async createWritable(opts = {}) {
      let buf = opts.keepExistingData ? new Uint8Array(store.get(name) || new Uint8Array(0)) : new Uint8Array(0)
      let pos = 0
      let closed = false
      const writeBytes = (data) => {
        const bytes = data instanceof Uint8Array ? data : new Uint8Array(data)
        if (pos + bytes.length > buf.length) {
          const next = new Uint8Array(pos + bytes.length)
          next.set(buf)
          buf = next
        }
        buf.set(bytes, pos)
        pos += bytes.length
      }
      return {
        async seek(at) { pos = Math.max(0, at | 0) },
        async write(data) {
          if (data && typeof data === 'object' && !(data instanceof Uint8Array) && !ArrayBuffer.isView(data)) {
            if (data.type === 'write') {
              if (typeof data.position === 'number') pos = Math.max(0, data.position | 0)
              writeBytes(data.data)
              return
            }
            if (data.type === 'truncate') { buf = buf.slice(0, Math.max(0, data.size | 0)); pos = Math.min(pos, buf.length); return }
          }
          writeBytes(data)
        },
        async truncate(size) {
          const n = Math.max(0, size | 0)
          buf = buf.length > n ? buf.slice(0, n) : (() => { const next = new Uint8Array(n); next.set(buf); return next })()
          pos = Math.min(pos, buf.length)
        },
        async close() {
          if (closed) return
          closed = true
          store.set(name, new Uint8Array(buf))
        },
        async abort() { closed = true },
      }
    },
  })
  const dirHandle = {
    async getFileHandle(name, opts = {}) {
      if (!files.has(name) && !opts.create) throw notFound('file not found: ' + name)
      if (!files.has(name)) files.set(name, new Uint8Array(0))
      return fileHandle(files, name)
    },
    async removeEntry(name) {
      if (!files.has(name)) throw notFound('file not found: ' + name)
      files.delete(name)
    },
  }
  const rootHandle = {
    async getDirectoryHandle(name, opts = {}) {
      if (name !== 'p2pdrive-parts') {
        if (opts.create) return {}
        throw notFound('dir not found')
      }
      return dirHandle
    },
  }
  return {
    storage: { async getDirectory() { return rootHandle } },
    files,
    readText(name) {
      const b = files.get(name)
      return b ? new TextDecoder().decode(b) : null
    },
  }
}

export function fakeSaveEnv(extra = {}) {
  const saved = []
  const state = { pickerCalls: 0, abortPicker: false }
  const idb = fakeIdb()
  const opfs = fakeOpfs()
  const env = {
    showSaveFilePicker: async ({ suggestedName }) => {
      state.pickerCalls += 1
      if (state.abortPicker) {
        const err = new Error('The user aborted a request.')
        err.name = 'AbortError'
        throw err
      }
      return {
        suggestedName,
        async createWritable() {
          const f = { name: suggestedName, chunks: [], closed: false, aborted: false }
          const chunks = []
          return {
            write: async (c) => { chunks.push(new Uint8Array(c)) },
            abort: async () => { f.aborted = true },
            close: async () => {
              f.chunks = chunks
              f.closed = true
              saved.push(f)
            },
          }
        },
      }
    },
    indexedDB: idb.indexedDB,
    storage: opfs.storage,
    Worker: null,
    document: null,
    URL: null,
    Blob: globalThis.Blob,
    setTimeout: null,
    ...extra,
  }
  return { env, saved, state, idb, opfs }
}

export function sha256Hex(bytes) {
  return createHash('sha256').update(bytes).digest('hex')
}

export function concatBytesChunks(chunks) {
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