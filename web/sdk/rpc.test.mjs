// rpc.test.mjs — 4 方法 JSON 帧客户端：字节级夹具 + 信封/错误/流式 blob.open。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { Mux } from './mux.js'
import { RpcClient, ByteReader, BlobBodyReader, encodeMsg, PROTOCOL_VERSION, MAX_MSG, CHUNK_CAP, SHARE_PAGE_CAP, SHARE_PAGE_DEFAULT } from './rpc.js'

const NODE = '0123456789abcdef0123456789abcdef'
const tick = () => new Promise((r) => setTimeout(r, 0))
const shaOf = (bytes) => createHash('sha256').update(bytes).digest('hex')

// 一个最小“服务端”：mux 对 + 每个入站流读一条请求 → handler(req, st) 自己写响应 → 关流。
function harness(handler) {
  let clientMux = null
  let serverMux = null
  const requests = []
  const errors = []
  serverMux = new Mux({
    send: (frame) => clientMux.handleData(frame),
    onStream: (st) => {
      ;(async () => {
        const reader = new ByteReader(st)
        try {
          const req = await reader.readMsg()
          requests.push(req)
          await handler(req, st, reader, { requests, errors })
          st.end()
        } catch (e) {
          errors.push(e)
          try {
            await st.write(encodeMsg({ ok: false, code: 'INTERNAL', msg: String((e && e.message) || e) }))
            st.end()
          } catch {}
        }
      })()
    },
  })
  clientMux = new Mux({ send: (frame) => serverMux.handleData(frame) })
  return { clientMux, serverMux, requests, errors }
}

// 把字节流包成 MuxStream 形状（read() 逐块返回）。
function chunkStream(chunks) {
  let i = 0
  return { read: async () => (i < chunks.length ? chunks[i++] : null) }
}

describe('rpc/帧字节级夹具（core.WriteMsg 同格式：4 字节大端长度 + UTF-8 JSON）', () => {
  it('encodeMsg 输出 = 长度前缀 + JSON 字节', () => {
    const out = encodeMsg({ v: 1, m: 'ping', id: 1 })
    const body = new TextEncoder().encode('{"v":1,"m":"ping","id":1}')
    const want = new Uint8Array(4 + body.length)
    new DataView(want.buffer).setUint32(0, body.length)
    want.set(body, 4)
    assert.deepEqual(Array.from(out), Array.from(want))
    // 手工断言大端：len=25 -> 00 00 00 19
    assert.equal(body.length, 25)
    assert.deepEqual(Array.from(out.subarray(0, 4)), [0, 0, 0, 25])
  })

  it('encodeMsg 的 p 字段按 {v,m,id,p} 顺序序列化（与 Go core.Request 字段序一致）', () => {
    const out = encodeMsg({ v: 1, m: 'blob.open', id: 7, p: { sha: 'a'.repeat(64), off: 0, n: 0 } })
    const json = new TextDecoder().decode(out.subarray(4))
    assert.equal(json, '{"v":1,"m":"blob.open","id":7,"p":{"sha":"' + 'a'.repeat(64) + '","off":0,"n":0}}')
  })

  it('手写 Go 夹具解码：{"ok":true,"t":123}', async () => {
    const fixture = Uint8Array.from([0, 0, 0, 19, ...new TextEncoder().encode('{"ok":true,"t":123}')])
    const msg = await new ByteReader(chunkStream([fixture])).readMsg()
    assert.deepEqual(msg, { ok: true, t: 123 })
  })

  it('同一帧被拆成多块 / 多帧粘一块都能读', async () => {
    const a = encodeMsg({ ok: true, t: 1 })
    const b = encodeMsg({ ok: false, code: 'RANGE', msg: 'off out of range' })
    const joined = new Uint8Array(a.length + b.length)
    joined.set(a, 0)
    joined.set(b, a.length)
    const reader = new ByteReader(chunkStream([joined.subarray(0, 2), joined.subarray(2, 7), joined.subarray(7)]))
    assert.deepEqual(await reader.readMsg(), { ok: true, t: 1 })
    assert.deepEqual(await reader.readMsg(), { ok: false, code: 'RANGE', msg: 'off out of range' })
  })

  it('短读 → ERR_TRUNCATED；空/超长帧 → ERR_PROTOCOL', async () => {
    // 声明 len=50 只给 3 字节
    const short = new ByteReader(chunkStream([Uint8Array.from([0, 0, 0, 50, 1, 2, 3])]))
    await assert.rejects(() => short.readMsg(), (e) => e.code === 'ERR_TRUNCATED')
    const empty = new ByteReader(chunkStream([Uint8Array.from([0, 0, 0, 0])]))
    await assert.rejects(() => empty.readMsg(), (e) => e.code === 'ERR_PROTOCOL')
    const tooBig = new ByteReader(chunkStream([Uint8Array.from([0, 0x10, 0, 1])])) // 0x00100001 = MAX_MSG+1
    assert.equal(MAX_MSG, 1 << 20)
    await assert.rejects(() => tooBig.readMsg(), (e) => e.code === 'ERR_PROTOCOL')
  })

  it('非法 JSON → ERR_PROTOCOL', async () => {
    const bad = new Uint8Array(4 + 3)
    new DataView(bad.buffer).setUint32(0, 3)
    bad.set(new TextEncoder().encode('{x}'), 4)
    await assert.rejects(() => new ByteReader(chunkStream([bad])).readMsg(), (e) => e.code === 'ERR_PROTOCOL')
  })
})

describe('rpc/RpcClient 4 方法', () => {
  it('hello：请求形状 {v:1,m:"hello",id,p:{v,caps,token}}，响应 node/scope 落到 client', async () => {
    const h = harness(async (req, st) => {
      if (req.m === 'hello') {
        await st.write(encodeMsg({ ok: true, node: { nodeId: NODE, proto: 'classic', caps: ['sha256', 'range'] }, scope: 'col' }))
      } else {
        await st.write(encodeMsg({ ok: false, code: 'UNSUPPORTED', msg: 'unknown' }))
      }
    })
    const client = new RpcClient(h.clientMux, { token: 'tok-1' })
    const res = await client.hello()
    assert.equal(client.node.nodeId, NODE)
    assert.equal(client.node.proto, 'classic')
    assert.deepEqual(client.node.caps, ['sha256', 'range'])
    assert.equal(client.scope, 'col')
    assert.deepEqual(res, { node: { nodeId: NODE, proto: 'classic', caps: ['sha256', 'range'] }, scope: 'col' })
    const req = h.requests[0]
    assert.equal(req.v, PROTOCOL_VERSION)
    assert.equal(req.m, 'hello')
    assert.equal(typeof req.id, 'number')
    assert.deepEqual(req.p, { v: 1, caps: ['sha256', 'range', 'chunk.v1'], token: 'tok-1' })
  })

  it('hello 无 token 时不带 token 字段；响应分多块到达也能拼出 JSON', async () => {
    const h = harness(async (req, st) => {
      const msg = encodeMsg({ ok: true, node: { nodeId: NODE, proto: 'classic', caps: [] }, scope: 'all' })
      // JSON 帧拆成两半（跨 DATA payload）写
      await st.write(msg.subarray(0, 10))
      await st.write(msg.subarray(10))
    })
    const client = new RpcClient(h.clientMux, {})
    await client.hello()
    assert.equal(client.scope, 'all')
    assert.equal(h.requests[0].p.token, undefined)
    assert.deepEqual(h.requests[0].p.caps, ['sha256', 'range', 'chunk.v1'])
  })

  it('错误信封 {ok:false,code,msg} → SdkError{code,method}', async () => {
    const h = harness(async (req, st) => {
      await st.write(encodeMsg({ ok: false, code: 'UNAUTHORIZED', msg: 'bad token' }))
    })
    const client = new RpcClient(h.clientMux, { token: 'bad' })
    await assert.rejects(
      () => client.hello(),
      (e) => e.name === 'SdkError' && e.code === 'UNAUTHORIZED' && e.msg === undefined && e.message === 'bad token' && e.method === 'hello',
    )
  })

  it('share.get → snapshot（请求 p={}）', async () => {
    const snap = { version: '0123456789abcdef', collections: [{ name: 'col', entries: [{ path: 'dir/a.bin', sha: 'b'.repeat(64), size: 3 }] }] }
    const h = harness(async (req, st) => {
      assert.equal(req.m, 'share.get')
      assert.deepEqual(req.p, {})
      await st.write(encodeMsg({ ok: true, snapshot: snap }))
    })
    const client = new RpcClient(h.clientMux, {})
    assert.deepEqual(await client.shareGet(), snap)
  })

  it('share.get 分页：对端声明 share.page.v1 时按 next 自动翻页并按合集名合并', async () => {
    const mk = (path) => ({ path, sha: 'c'.repeat(64), size: 1 })
    const h = harness(async (req, st) => {
      if (req.m === 'hello') {
        await st.write(encodeMsg({ ok: true, node: { nodeId: NODE, proto: 'classic', caps: ['sha256', 'range', SHARE_PAGE_CAP] }, scope: 'all' }))
        return
      }
      assert.equal(req.m, 'share.get')
      if (!req.p.after) {
        assert.equal(req.p.limit, SHARE_PAGE_DEFAULT)
        await st.write(
          encodeMsg({
            ok: true,
            snapshot: { version: 'v1', collections: [{ name: 'colA', entries: [mk('a/1')] }, { name: 'colB', entries: [mk('b/1')] }] },
            next: '2',
          }),
        )
      } else {
        assert.equal(req.p.after, '2')
        assert.equal(req.p.limit, SHARE_PAGE_DEFAULT)
        await st.write(encodeMsg({ ok: true, snapshot: { version: 'v1', collections: [{ name: 'colB', entries: [mk('b/2')] }] }, next: '' }))
      }
    })
    const client = new RpcClient(h.clientMux, {})
    await client.hello()
    const snap = await client.shareGet()
    assert.equal(snap.version, 'v1')
    assert.equal(snap.collections.length, 2)
    assert.equal(snap.collections[0].name, 'colA')
    assert.deepEqual(snap.collections[0].entries.map((e) => e.path), ['a/1'])
    assert.equal(snap.collections[1].name, 'colB')
    assert.deepEqual(snap.collections[1].entries.map((e) => e.path), ['b/1', 'b/2'])
  })

  it('share.get 分页：页间 version 变化 → 整体重拉；游标不前进 → ERR_PROTOCOL', async () => {
    const mk = (path) => ({ path, sha: 'c'.repeat(64), size: 1 })
    let n = 0
    const h = harness(async (req, st) => {
      if (req.m === 'hello') {
        await st.write(encodeMsg({ ok: true, node: { nodeId: NODE, proto: 'classic', caps: [SHARE_PAGE_CAP] }, scope: 'all' }))
        return
      }
      n += 1
      if (n === 1) {
        await st.write(encodeMsg({ ok: true, snapshot: { version: 'v1', collections: [{ name: 'col', entries: [mk('1')] }] }, next: '1' }))
      } else if (n === 2) {
        await st.write(encodeMsg({ ok: true, snapshot: { version: 'v2', collections: [{ name: 'col', entries: [mk('2')] }] }, next: '' }))
      } else if (n === 3) {
        await st.write(encodeMsg({ ok: true, snapshot: { version: 'v3', collections: [{ name: 'col', entries: [mk('3')] }] }, next: '' }))
      } else if (n === 4) {
        await st.write(encodeMsg({ ok: true, snapshot: { version: 'v3', collections: [{ name: 'col', entries: [mk('5')] }] }, next: '1' }))
      } else {
        // 游标不前进：after=1 时仍回 next=1。
        await st.write(encodeMsg({ ok: true, snapshot: { version: 'v3', collections: [{ name: 'col', entries: [mk('6')] }] }, next: req.p.after }))
      }
    })
    const client = new RpcClient(h.clientMux, {})
    await client.hello()
    const snap = await client.shareGet()
    assert.equal(snap.version, 'v3')
    assert.deepEqual(snap.collections[0].entries.map((e) => e.path), ['3'])
    await assert.rejects(
      () => client.shareGet(),
      (e) => e.code === 'ERR_PROTOCOL' && /did not advance/.test(e.message),
    )
  })

  it('blob.open：header 平铺 + 原始字节流（含 off/n 与分块）', async () => {
    const data = new TextEncoder().encode('0123456789')
    const h = harness(async (req, st) => {
      assert.equal(req.m, 'blob.open')
      assert.deepEqual(req.p, { sha: shaOf(data), off: 3, n: 4 })
      await st.write(encodeMsg({ ok: true, sha: req.p.sha, size: data.length, off: 3, n: 4 }))
      await st.write(data.subarray(3, 5))
      await st.write(data.subarray(5, 7))
    })
    const client = new RpcClient(h.clientMux, {})
    const { header, body } = await client.blobOpen(shaOf(data), { off: 3, n: 4 })
    assert.deepEqual(header, { sha: shaOf(data), size: 10, off: 3, n: 4 })
    const parts = []
    for (;;) {
      const c = await body.read()
      if (c === null) break
      parts.push(c)
    }
    assert.equal(new TextDecoder().decode(Buffer.concat(parts.map((p) => Buffer.from(p)))), '3456')
    body.close()
  })

  it('blob.open 空 blob（n=0）→ body.read() 直接 null', async () => {
    const h = harness(async (req, st) => {
      await st.write(encodeMsg({ ok: true, sha: req.p.sha, size: 0, off: 0, n: 0 }))
    })
    const client = new RpcClient(h.clientMux, {})
    const { header, body } = await client.blobOpen('c'.repeat(64), {})
    assert.equal(header.n, 0)
    assert.equal(await body.read(), null)
  })

  it('blob.open 响应字节不足 n → ERR_TRUNCATED', async () => {
    const h = harness(async (req, st) => {
      await st.write(encodeMsg({ ok: true, sha: req.p.sha, size: 10, off: 0, n: 10 }))
      await st.write(new TextEncoder().encode('abc'))
    })
    const client = new RpcClient(h.clientMux, {})
    const { body } = await client.blobOpen('d'.repeat(64), {})
    assert.equal(new TextDecoder().decode(await body.read()), 'abc')
    await assert.rejects(() => body.read(), (e) => e.code === 'ERR_TRUNCATED')
  })

  it('ping 返回 RTT 数字；closed 后调用 → ERR_CLOSED', async () => {
    const h = harness(async (req, st) => {
      await st.write(encodeMsg({ ok: true, t: 1700000000000000000 }))
    })
    const client = new RpcClient(h.clientMux, {})
    const rtt = await client.ping()
    assert.equal(typeof rtt, 'number')
    assert.ok(rtt >= 0)
    client.close()
    await assert.rejects(() => client.ping(), (e) => e.code === 'ERR_CLOSED')
  })

  it('hello 响应缺 node.nodeId → ERR_PROTOCOL', async () => {
    const h = harness(async (req, st) => {
      await st.write(encodeMsg({ ok: true, scope: 'all' }))
    })
    const client = new RpcClient(h.clientMux, {})
    await assert.rejects(() => client.hello(), (e) => e.code === 'ERR_PROTOCOL')
  })

  it('BlobBodyReader 可单测：remain 截断 + close 幂等', async () => {
    const reader = new ByteReader(chunkStream([new TextEncoder().encode('abcdefgh'), new TextEncoder().encode('ij')]))
    let ended = 0
    const body = new BlobBodyReader(reader, { end: () => ended++ }, 4)
    assert.equal(new TextDecoder().decode(await body.read()), 'abcd')
    assert.equal(await body.read(), null)
    body.close()
    body.close()
    assert.equal(ended, 1)
  })
})

describe('rpc/x.chunk.*（chunk.v1 additive 扩展）', () => {
  const FILE = 'a'.repeat(64)
  const A = new TextEncoder().encode('abcd')
  const B = new TextEncoder().encode('xyz')
  const CH = [
    { i: 0, off: 0, n: 4, sha: shaOf(A) },
    { i: 1, off: 4, n: 3, sha: shaOf(B) },
  ]

  it('chunkManifest：请求 {fileSha,after?,limit?}，归一化 chunks；hasCap 读 hello.node.caps', async () => {
    const h = harness(async (req, st) => {
      assert.equal(req.m, 'x.chunk.manifest')
      assert.deepEqual(req.p, { fileSha: FILE, after: 1, limit: 2 })
      await st.write(encodeMsg({ ok: true, fileSha: FILE, size: 7, chunkSize: 4, chunkCount: 2, chunks: [CH[1]], next: 2 }))
    })
    const client = new RpcClient(h.clientMux, {})
    client.node = { nodeId: NODE, proto: 'classic', caps: ['sha256', 'range', CHUNK_CAP] }
    assert.equal(client.hasCap(CHUNK_CAP), true)
    assert.equal(client.hasCap('nope'), false)
    const page = await client.chunkManifest(FILE, { after: 1, limit: 2 })
    assert.deepEqual(page, { fileSha: FILE, size: 7, chunkSize: 4, chunkCount: 2, chunks: [CH[1]], next: 2 })
  })

  it('fetchChunkManifest：按 next 自动分页并校验元数据/连续索引/总大小', async () => {
    const h = harness(async (req, st) => {
      const after = req.p.after || 0
      const chunks = after === 0 ? [CH[0]] : [CH[1]]
      await st.write(encodeMsg({ ok: true, fileSha: FILE, size: 7, chunkSize: 4, chunkCount: 2, chunks, next: after + chunks.length }))
    })
    const client = new RpcClient(h.clientMux, {})
    const m = await client.fetchChunkManifest(FILE)
    assert.deepEqual(m, { fileSha: FILE, size: 7, chunkSize: 4, chunkCount: 2, chunks: CH })
    assert.deepEqual(h.requests.map((r) => r.p), [{ fileSha: FILE }, { fileSha: FILE, after: 1 }])
  })

  it('fetchChunkManifest：分页不前进 / 元数据变化 / 空文件大小非 0 → ERR_PROTOCOL', async () => {
    const h = harness(async (req, st) => {
      await st.write(encodeMsg({ ok: true, fileSha: FILE, size: 7, chunkSize: 4, chunkCount: 2, chunks: [], next: 0 }))
    })
    const client = new RpcClient(h.clientMux, {})
    await assert.rejects(() => client.fetchChunkManifest(FILE), (e) => e.code === 'ERR_PROTOCOL')
    const h2 = harness(async (req, st) => {
      await st.write(encodeMsg({ ok: true, fileSha: FILE, size: 1, chunkSize: 4, chunkCount: 0, chunks: [], next: 0 }))
    })
    await assert.rejects(() => new RpcClient(h2.clientMux, {}).fetchChunkManifest(FILE), (e) => e.code === 'ERR_PROTOCOL')
  })

  it('openChunk：header + 原始字节流，校验 idx/sha/size；错误信封走 NOT_FOUND', async () => {
    const h = harness(async (req, st) => {
      assert.equal(req.m, 'x.chunk.open')
      assert.deepEqual(req.p, { fileSha: FILE, idx: 1 })
      await st.write(encodeMsg({ ok: true, fileSha: FILE, idx: 1, sha: CH[1].sha, size: 3 }))
      await st.write(B.subarray(0, 2))
      await st.write(B.subarray(2))
    })
    const client = new RpcClient(h.clientMux, {})
    const { header, body } = await client.openChunk(FILE, 1)
    assert.deepEqual(header, { fileSha: FILE, idx: 1, sha: CH[1].sha, size: 3 })
    const parts = []
    for (;;) {
      const p = await body.read()
      if (p === null) break
      parts.push(p)
    }
    assert.equal(new TextDecoder().decode(Buffer.concat(parts.map((x) => Buffer.from(x)))), 'xyz')
    body.close()

    const h2 = harness(async (req, st) => {
      await st.write(encodeMsg({ ok: false, code: 'NOT_FOUND', msg: 'chunk: not found' }))
    })
    await assert.rejects(() => new RpcClient(h2.clientMux, {}).openChunk(FILE, 9), (e) => e.code === 'NOT_FOUND')

    const h3 = harness(async (req, st) => {
      await st.write(encodeMsg({ ok: true, fileSha: FILE, idx: 0, sha: CH[0].sha, size: -1 }))
    })
    await assert.rejects(() => new RpcClient(h3.clientMux, {}).openChunk(FILE, 0), (e) => e.code === 'ERR_PROTOCOL')
  })
})