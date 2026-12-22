// panel.test.mjs — 保证 web/panel/panel.html 是单文件、无外链，且内联 sdk 与 web/sdk 源码逐字节一致（防漂移）。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { bundleSdk, BEGIN_MARK, END_MARK, SDK_ORDER, stripModuleSyntax } from '../panel/build.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const panelPath = join(here, '..', 'panel', 'panel.html')

describe('panel/panel.html 单文件约束', () => {
  it('内联 sdk 段与 web/sdk 源码完全一致（若不一致运行 node web/panel/build.mjs 重新生成）', () => {
    const html = readFileSync(panelPath, 'utf8').replace(/\r\n/g, '\n')
    const i = html.indexOf(BEGIN_MARK)
    const j = html.indexOf(END_MARK)
    assert.ok(i >= 0 && j > i, 'panel.html 缺少 sdk:begin / sdk:end 标记')
    assert.equal(html.slice(i, j + END_MARK.length), bundleSdk(here))
  })

  it('没有外链脚本 / 样式 / 图片，也没有 import ... from', () => {
    const html = readFileSync(panelPath, 'utf8')
    assert.ok(!/<script[^>]+\bsrc\s*=/i.test(html), 'panel.html 不应有外链 <script src=...>')
    assert.ok(!/<link[^>]+\bhref\s*=/i.test(html), 'panel.html 不应有 <link href=...>')
    // 注意：sdk 的 buildSignalUrl 里有 'https://' / 'http://' 字面量（scheme 归一化，不是外链），所以只查资源引用位。
    assert.ok(!/\b(?:src|href)\s*=\s*["']?https?:/i.test(html), 'panel.html 不应有 http(s) 资源引用')
    assert.ok(!/@import\b/i.test(html), 'panel.html 不应有 CSS @import')
    assert.ok(!/url\(\s*["']?https?:/i.test(html), 'panel.html 不应有远程 url(...) 资源')
    assert.ok(!/^\s*import\s.+\bfrom\s+['"]/m.test(html), 'panel.html 内联脚本不应含 import ... from')
    assert.ok(!/^\s*export\s+/m.test(html), 'panel.html 内联脚本不应含 export 声明')
  })

  it('支持 #u= 邀请入口与保存按钮；用 DOM API 渲染（不拼 innerHTML）', () => {
    const html = readFileSync(panelPath, 'utf8')
    assert.ok(html.includes("#u="), '说明里应写 #u= 入口')
    assert.ok(html.includes("location.hash"), '应读取 location.hash')
    assert.ok(html.includes('client.save('), '应有保存调用')
    assert.ok(!/\.innerHTML\s*=/.test(html), '不应用 innerHTML 写入远端数据（XSS）')
  })
})

describe('panel/build.mjs 打包规则', () => {
  it('SDK_ORDER 与 web/sdk 下全部运行时 .js 模块一一对应', () => {
    const actual = readdirSync(here)
      .filter((f) => f.endsWith('.js'))
      .sort()
    assert.deepEqual(actual, SDK_ORDER.slice().sort())
  })

  it('stripModuleSyntax 剥掉 import / re-export 行和 export 前缀', () => {
    const src = "import { a } from './a.js'\nexport { x } from './b.js'\nexport class Foo {}\nexport async function bar() {}\nexport const BAZ = 1\n"
    assert.equal(stripModuleSyntax(src), 'class Foo {}\nasync function bar() {}\nconst BAZ = 1')
  })
})