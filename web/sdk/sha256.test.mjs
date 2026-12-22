// sha256.test.mjs — 增量 SHA-256 正确性（oracle 用 node:crypto，不用本包 WebCrypto 分支，避免自证自洽）。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { Sha256, sha256Hex } from './sha256.js'

const oracle = (bytes) => createHash('sha256').update(bytes).digest('hex')

function makeBytes(n, seed) {
  const b = new Uint8Array(n)
  let x = (seed >>> 0) || 1
  for (let i = 0; i < n; i++) {
    x = (x * 1664525 + 1013904223) >>> 0
    b[i] = x >>> 24
  }
  return b
}

describe('sha256/已知向量', () => {
  it('空内容与 NIST 标准串', async () => {
    assert.equal(new Sha256().digestHex(), 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855')
    assert.equal(await sha256Hex(new Uint8Array(0)), oracle(new Uint8Array(0)))
    const abc = new TextEncoder().encode('abc')
    assert.equal(new Sha256().update(abc).digestHex(), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad')
    assert.equal(await sha256Hex(abc), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad')
    const long = new TextEncoder().encode('abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq')
    assert.equal(new Sha256().update(long).digestHex(), '248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1')
  })
})

describe('sha256/与 node:crypto 逐长度比对', () => {
  it('0..200 与块边界 55/56/57/63/64/65/127/128/129 及大块', () => {
    const lens = new Set()
    for (let i = 0; i <= 200; i++) lens.add(i)
    for (const n of [255, 256, 257, 511, 512, 513, 1000, 4096, 65536, 65537]) lens.add(n)
    for (const n of lens) {
      const bytes = makeBytes(n, n + 7)
      assert.equal(new Sha256().update(bytes).digestHex(), oracle(bytes), `len=${n}`)
    }
  })

  it('一次性接口与 oracle 一致', async () => {
    for (const n of [0, 1, 63, 64, 65, 1000, 100000]) {
      const bytes = makeBytes(n, n + 3)
      assert.equal(await sha256Hex(bytes), oracle(bytes), `len=${n}`)
    }
  })
})

describe('sha256/增量 update', () => {
  it('任意切分方式结果一致（含 1 字节切片）', () => {
    const bytes = makeBytes(1000, 42)
    const want = oracle(bytes)
    assert.equal(new Sha256().update(bytes).digestHex(), want)
    const parts = new Sha256()
    for (let i = 0; i < bytes.length; i += 7) parts.update(bytes.subarray(i, Math.min(i + 7, bytes.length)))
    assert.equal(parts.digestHex(), want)
    const byteByByte = new Sha256()
    for (let i = 0; i < 300; i++) byteByByte.update(bytes.subarray(i, i + 1))
    assert.equal(byteByByte.digestHex(), oracle(bytes.subarray(0, 300)))
  })

  it('跨 64 字节块边界切分结果一致', () => {
    const bytes = makeBytes(300, 9)
    const a = new Sha256()
    a.update(bytes.subarray(0, 64))
    a.update(bytes.subarray(64))
    assert.equal(a.digestHex(), oracle(bytes))
  })

  it('接受 ArrayBuffer 与 DataView；update 链式返回 this', () => {
    const bytes = makeBytes(100, 5)
    assert.equal(new Sha256().update(bytes.buffer).digestHex(), oracle(bytes))
    assert.equal(new Sha256().update(new DataView(bytes.buffer)).digestHex(), oracle(bytes))
    const s = new Sha256()
    assert.equal(s.update(new Uint8Array([1])), s)
  })
})

describe('sha256/digestHex 幂等', () => {
  it('重复调用结果一致，且调用后还能继续 update', () => {
    const enc = new TextEncoder()
    const s = new Sha256().update(enc.encode('abc'))
    const a = s.digestHex()
    assert.equal(a, s.digestHex())
    assert.equal(s.update(enc.encode('d')).digestHex(), oracle(enc.encode('abcd')))
  })

  it('非字节输入抛 TypeError', () => {
    assert.throws(() => new Sha256().update('abc'), TypeError)
  })
})