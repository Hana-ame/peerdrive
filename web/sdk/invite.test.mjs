// invite.test.mjs — p2pdrive://<nodeID>?s=&t=&d= 解析（与 identity.ParseInvite 语义对齐）。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { parseInvite } from './invite.js'

const NODE = '0123456789abcdef0123456789abcdef'

describe('invite/parseInvite', () => {
  it('完整 URI：字段齐全且 query 做 URL 解码', () => {
    const uri = `p2pdrive://${NODE}?s=${encodeURIComponent('wss://signal.example.com')}&t=v1.abc_DEF-123&p=classic&d=${encodeURIComponent('1.2.3.4:9999')}`
    const inv = parseInvite(uri)
    assert.deepEqual(inv, {
      nodeId: NODE,
      signal: 'wss://signal.example.com',
      token: 'v1.abc_DEF-123',
      proto: 'classic',
      direct: '1.2.3.4:9999',
      directs: ['1.2.3.4:9999'],
      uri,
    })
  })

  it('缺省字段 = 空串（s=&t=&d= 与完全不带 query 等价）', () => {
    assert.deepEqual(parseInvite(`p2pdrive://${NODE}`), { nodeId: NODE, signal: '', token: '', proto: '', direct: '', directs: [], uri: `p2pdrive://${NODE}` })
    const inv = parseInvite(`p2pdrive://${NODE}?s=&t=&d=`)
    assert.equal(inv.signal, '')
    assert.equal(inv.token, '')
    assert.equal(inv.proto, '')
    assert.equal(inv.direct, '')
    assert.deepEqual(inv.directs, [])
  })

  it('重复 d= 参数全部收入 directs 并去重保序', () => {
    const uri = `p2pdrive://${NODE}?d=${encodeURIComponent('192.168.1.10:9000')}&d=&d=${encodeURIComponent('10.0.0.5:9000')}&d=${encodeURIComponent('192.168.1.10:9000')}`
    const inv = parseInvite(uri)
    assert.equal(inv.direct, '192.168.1.10:9000')
    assert.deepEqual(inv.directs, ['192.168.1.10:9000', '10.0.0.5:9000'])
  })

  it('nodeID 大小写归一为小写', () => {
    assert.equal(parseInvite(`p2pdrive://${NODE.toUpperCase()}`).nodeId, NODE)
  })

  it('query 顺序无关、未知参数忽略、首尾空白容忍', () => {
    const inv = parseInvite(`  p2pdrive://${NODE}?t=tok&x=1&s=${encodeURIComponent('wss://s.example')}  `)
    assert.equal(inv.token, 'tok')
    assert.equal(inv.signal, 'wss://s.example')
    assert.equal(inv.direct, '')
  })

  it('脏输入拒绝（ERR_INVITE）', () => {
    const bad = [
      '',
      '   ',
      'http://' + NODE,
      'p2pdrive://' + NODE.slice(1),
      'p2pdrive://' + NODE + '0',
      'p2pdrive://' + 'z'.repeat(32),
      'p2pdrive://' + NODE + ':1234',
      'p2pdrive://',
      'not a uri',
      'p2pdrive:/' + NODE,
    ]
    for (const u of bad) {
      assert.throws(() => parseInvite(u), (e) => e.code === 'ERR_INVITE', `should reject: ${JSON.stringify(u)}`)
    }
    assert.throws(() => parseInvite(123), (e) => e.code === 'ERR_INVITE')
    assert.throws(() => parseInvite(null), (e) => e.code === 'ERR_INVITE')
  })
})