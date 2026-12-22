#!/usr/bin/env node
// e2e-browser.mjs — golden 3/3 BrowserSave：真实 gop2pdrive 节点 + 真实 Chromium headless + web/sdk。
//
// 自己拉起：
//   1. 本地 PeerJS 兼容 WS 信令（脚本内实现，仅测试用，不属于产品）；
//   2. p2pdrive serve --proto classic --signal ws://127.0.0.1:<sig>；
//   3. 从仓库根目录静态托管 web/sdk + 一个最小 e2e 页面；
//   4. 无头 Chrome 打开页面，SDK connect → share → save（FSA 写入器由页面 fake env 捕获字节），
//      页面自己用 crypto.subtle 重新算整文件 sha256 并 POST /result。
//
// 用法：node scripts/e2e-browser.mjs <p2pdrive-bin> <workdir>
// 环境：CHROME=/path/to/chrome 可覆盖浏览器路径。
import { createHash, randomBytes } from 'node:crypto'
import { spawn, execFileSync } from 'node:child_process'
import { createServer } from 'node:http'
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const [bin, workArg] = process.argv.slice(2)
if (!bin || !workArg) {
  console.error('usage: node scripts/e2e-browser.mjs <p2pdrive-bin> <workdir>')
  process.exit(2)
}
const root = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const work = resolve(workArg)
rmSync(work, { recursive: true, force: true })
mkdirSync(work, { recursive: true })
const storage = join(work, 'storage')
const dataPath = join(work, 'movie.bin')

const data = randomBytes(2 * 1024 * 1024 + 137)
writeFileSync(dataPath, data)
const expectedSha = createHash('sha256').update(data).digest('hex')
const expectedSize = data.length
const entryPath = 'colC/video/movie.bin'

execFileSync(bin, ['ingest', dataPath, '--storage', storage, '--collection', 'colC', '--path', 'video/movie.bin', '--copy'], { stdio: 'pipe' })
const idOut = execFileSync(bin, ['id', '--storage', storage, '--signal', ''], { encoding: 'utf8' })
const nodeID = (idOut.match(/^nodeID:\s*(\S+)/m) || [])[1]
const tokOut = execFileSync(bin, ['token', '--storage', storage, '--scope', 'colC', '--signal', '', '--ttl', '1h'], { encoding: 'utf8' })
const token = (tokOut.match(/^token:\s*(\S+)/m) || [])[1]
if (!nodeID || !token) throw new Error('failed to parse id/token output')

// ---- 最小 PeerJS 兼容信令（WebSocket 服务端，仅测试用） ----
const wsClients = new Map() // id -> { socket, id, buf, frag, closed }

function encodeWS(opcode, payload) {
  const len = payload.length
  let header
  if (len < 126) {
    header = Buffer.from([0x80 | opcode, len])
  } else if (len < 65536) {
    header = Buffer.alloc(4)
    header[0] = 0x80 | opcode
    header[1] = 126
    header.writeUInt16BE(len, 2)
  } else {
    header = Buffer.alloc(10)
    header[0] = 0x80 | opcode
    header[1] = 127
    header.writeUInt32BE(Math.floor(len / 2 ** 32), 2)
    header.writeUInt32BE(len >>> 0, 6)
  }
  return Buffer.concat([header, payload])
}

function sendWS(socket, text) {
  if (!socket || socket.destroyed) return
  try {
    socket.write(encodeWS(0x1, Buffer.from(text, 'utf8')))
  } catch {}
}

function sendJSON(socket, obj) {
  sendWS(socket, JSON.stringify(obj))
}

function handleSignalMessage(c, text) {
  let m
  try {
    m = JSON.parse(text)
  } catch {
    return
  }
  if (!m || typeof m.type !== 'string') return
  if (m.type === 'HEARTBEAT') {
    sendJSON(c.socket, { type: 'HEARTBEAT' })
    return
  }
  if (!m.dst) return
  const target = wsClients.get(m.dst)
  if (!target || target.closed) {
    sendJSON(c.socket, { type: 'ERROR', payload: 'PEER-UNAVAILABLE' })
    return
  }
  const out = { type: m.type, src: c.id }
  if (m.payload !== undefined) out.payload = m.payload
  sendJSON(target.socket, out)
}

function parseWSFrames(c) {
  for (;;) {
    const b = c.buf
    if (b.length < 2) return
    const b0 = b[0]
    const b1 = b[1]
    const fin = (b0 & 0x80) !== 0
    const opcode = b0 & 0x0f
    const masked = (b1 & 0x80) !== 0
    let len = b1 & 0x7f
    let off = 2
    if (len === 126) {
      if (b.length < 4) return
      len = b.readUInt16BE(2)
      off = 4
    } else if (len === 127) {
      if (b.length < 10) return
      const hi = b.readUInt32BE(2)
      const lo = b.readUInt32BE(6)
      len = hi * 2 ** 32 + lo
      off = 10
    }
    let mask = null
    if (masked) {
      if (b.length < off + 4) return
      mask = b.subarray(off, off + 4)
      off += 4
    }
    if (b.length < off + len) return
    const payload = Buffer.from(b.subarray(off, off + len))
    if (mask) for (let i = 0; i < payload.length; i++) payload[i] ^= mask[i % 4]
    c.buf = b.subarray(off + len)
    if (opcode === 0x8) {
      try {
        c.socket.end()
      } catch {}
      return
    }
    if (opcode === 0x9) {
      c.socket.write(encodeWS(0xa, payload))
      continue
    }
    if (opcode === 0xa) continue
    if (opcode === 0x1 || opcode === 0x2) {
      c.frag = payload
      if (fin) {
        const text = c.frag.toString('utf8')
        c.frag = null
        handleSignalMessage(c, text)
      }
    } else if (opcode === 0x0 && c.frag) {
      c.frag = Buffer.concat([c.frag, payload])
      if (fin) {
        const text = c.frag.toString('utf8')
        c.frag = null
        handleSignalMessage(c, text)
      }
    }
  }
}

let resolveResult
const resultPromise = new Promise((res, rej) => {
  resolveResult = res
  void rej
})

const pageHTML = `<!doctype html><meta charset="utf-8"><title>p2pdrive e2e</title>
<script type="module">
import { connect } from '/web/sdk/index.js'
const q = new URLSearchParams(location.search)
const invite = q.get('invite')
const path = q.get('path')
const expectedSha = q.get('sha')
const expectedSize = Number(q.get('size'))
const post = (obj) => fetch('/result', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(obj) })
try {
  const chunks = []
  let saved = null
  const env = {
    showSaveFilePicker: async () => ({
      createWritable: async () => {
        let total = 0
        return {
          write: async (ch) => { const b = ch instanceof Uint8Array ? ch : new Uint8Array(ch); chunks.push(b.slice()); total += b.length },
          close: async () => {
            const buf = await new Blob(chunks).arrayBuffer()
            const dig = await crypto.subtle.digest('SHA-256', buf)
            const hex = [...new Uint8Array(dig)].map((x) => x.toString(16).padStart(2, '0')).join('')
            saved = { bytes: total, sha: hex }
          },
          abort: async () => {},
        }
      },
    }),
  }
  const client = await connect(invite, { iceServers: [], env })
  const res = await client.save(path, {})
  client.close()
  const shaOk = !!(saved && saved.sha === expectedSha && saved.bytes === expectedSize)
  await post({ ok: true, bytes: res.bytes, shaOk, savedBytes: saved && saved.bytes, savedSha: saved && saved.sha })
} catch (e) {
  await post({ ok: false, error: String((e && e.stack) || e) })
}
</script>`

const server = createServer((req, res) => {
  const u = new URL(req.url, 'http://127.0.0.1')
  if (req.method === 'POST' && u.pathname === '/result') {
    let body = ''
    req.on('data', (d) => (body += d))
    req.on('end', () => {
      res.writeHead(204).end()
      try {
        resolveResult(JSON.parse(body))
      } catch (e) {
        resolveResult({ ok: false, error: 'bad result json: ' + e })
      }
    })
    return
  }
  if (req.method === 'GET' && u.pathname === '/e2e.html') {
    res.writeHead(200, { 'content-type': 'text/html; charset=utf-8', 'cache-control': 'no-store' }).end(pageHTML)
    return
  }
  if (req.method === 'GET' && u.pathname.startsWith('/web/sdk/')) {
    const rel = decodeURIComponent(u.pathname.slice('/web/sdk/'.length))
    if (rel.includes('..') || rel.includes('\\') || !rel.endsWith('.js')) {
      res.writeHead(404).end('not found')
      return
    }
    const fp = join(root, 'web', 'sdk', rel)
    if (!existsSync(fp)) {
      res.writeHead(404).end('not found')
      return
    }
    res.writeHead(200, { 'content-type': 'text/javascript; charset=utf-8', 'cache-control': 'no-store' }).end(readFileSync(fp))
    return
  }
  res.writeHead(404).end('not found')
})

server.on('upgrade', (req, socket) => {
  const u = new URL(req.url, 'http://127.0.0.1')
  if (u.pathname !== '/peerjs') {
    socket.destroy()
    return
  }
  const key = req.headers['sec-websocket-key']
  if (!key) {
    socket.destroy()
    return
  }
  const accept = createHash('sha1').update(key + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11').digest('base64')
  socket.write('HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ' + accept + '\r\n\r\n')
  socket.setNoDelay(true)
  const id = u.searchParams.get('id') || ''
  const c = { socket, id, buf: Buffer.alloc(0), frag: null, closed: false }
  const old = wsClients.get(id)
  if (old && old !== c) {
    try {
      old.socket.end()
    } catch {}
  }
  wsClients.set(id, c)
  sendJSON(socket, { type: 'OPEN' })
  const close = () => {
    if (c.closed) return
    c.closed = true
    if (wsClients.get(id) === c) wsClients.delete(id)
  }
  socket.on('data', (d) => {
    c.buf = Buffer.concat([c.buf, d])
    parseWSFrames(c)
  })
  socket.on('close', close)
  socket.on('error', close)
})

await new Promise((resolveListen) => server.listen(0, '127.0.0.1', resolveListen))
const httpPort = server.address().port
const wsURL = `ws://127.0.0.1:${httpPort}`
const invite = `p2pdrive://${nodeID}?s=${encodeURIComponent(wsURL)}&t=${encodeURIComponent(token)}`

const serveErr = []
const serveProc = spawn(bin, ['serve', '--storage', storage, '--api', '127.0.0.1:0', '--signal', wsURL, '--proto', 'classic', '--listen', '127.0.0.1:0'], {
  stdio: ['ignore', 'ignore', 'pipe'],
})
serveProc.stderr.on('data', (d) => serveErr.push(d.toString()))

function findChrome() {
  if (process.env.CHROME && existsSync(process.env.CHROME)) return process.env.CHROME
  for (const name of ['google-chrome', 'google-chrome-stable', 'chromium', 'chromium-browser', 'chrome']) {
    try {
      const out = execFileSync('which', [name], { encoding: 'utf8' }).trim()
      if (out) return out
    } catch {}
  }
  return null
}

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms))
}

async function main() {
  const regDeadline = Date.now() + 15000
  while (!wsClients.has(nodeID)) {
    if (Date.now() > regDeadline) throw new Error('native node did not register on local signaling\n' + serveErr.join(''))
    await sleep(100)
  }
  const chrome = findChrome()
  if (!chrome) throw new Error('no Chrome/Chromium found (set CHROME=/path/to/chrome)')
  const profile = join(work, 'chrome-profile')
  const pageURL = `http://127.0.0.1:${httpPort}/e2e.html?invite=${encodeURIComponent(invite)}&path=${encodeURIComponent(entryPath)}&sha=${expectedSha}&size=${expectedSize}`
  const chromeLogs = []
  const chromeProc = spawn(chrome, [
    '--headless=new',
    '--no-sandbox',
    '--disable-gpu',
    '--disable-dev-shm-usage',
    '--disable-background-timer-throttling',
    '--disable-renderer-backgrounding',
    '--disable-backgrounding-occluded-windows',
    `--user-data-dir=${profile}`,
    pageURL,
  ], { stdio: ['ignore', 'ignore', 'pipe'] })
  chromeProc.stderr.on('data', (d) => chromeLogs.push(d.toString()))
  try {
    const result = await Promise.race([
      resultPromise,
      sleep(90000).then(() => ({ ok: false, error: 'timeout waiting for /result (90s)' })),
    ])
    if (!result || !result.ok || !result.shaOk || result.bytes !== expectedSize || result.savedBytes !== expectedSize) {
      throw new Error('BrowserSave failed: ' + JSON.stringify(result) + '\nchrome:\n' + chromeLogs.join('').slice(-4000) + '\nserve:\n' + serveErr.join('').slice(-2000))
    }
    console.log(`PASS: BrowserSave bytes=${result.bytes} sha=${result.savedSha}`)
  } finally {
    try {
      chromeProc.kill('SIGKILL')
    } catch {}
  }
}

try {
  await main()
  process.exitCode = 0
} catch (e) {
  console.error(e && e.stack ? e.stack : String(e))
  process.exitCode = 1
} finally {
  try {
    serveProc.kill('SIGTERM')
  } catch {}
  try {
    server.close()
  } catch {}
  for (const c of wsClients.values()) {
    try {
      c.socket.destroy()
    } catch {}
  }
}