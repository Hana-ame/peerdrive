// console-pages.test.mjs — GitHub Pages 网页控制台的单文件约束与静态校验。
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'
import { bundleSdk, BEGIN_MARK, END_MARK } from '../panel/build.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const pagePath = join(here, '..', 'console-pages', 'index.html')
const html = readFileSync(pagePath, 'utf8').replace(/\r\n/g, '\n')

describe('console-pages/index.html 单文件约束', () => {
  it('内联 sdk 段与 web/sdk 源码完全一致（若不一致运行 node web/console-pages/build.mjs）', () => {
    const i = html.indexOf(BEGIN_MARK)
    const j = html.indexOf(END_MARK)
    assert.ok(i >= 0 && j > i, 'index.html 缺少 sdk:begin / sdk:end 标记')
    assert.equal(html.slice(i, j + END_MARK.length), bundleSdk(here))
  })

  it('没有外链脚本 / 样式 / 图片，也没有 import ... from / export', () => {
    assert.ok(!/<script[^>]+\bsrc\s*=/i.test(html), '不应有外链 <script src=...>')
    assert.ok(!/<link[^>]+\bhref\s*=/i.test(html), '不应有 <link href=...>')
    assert.ok(!/\b(?:src|href)\s*=\s*["']?https?:/i.test(html), '不应有 http(s) 资源引用')
    assert.ok(!/@import\b/i.test(html), '不应有 CSS @import')
    assert.ok(!/url\(\s*["']?https?:/i.test(html), '不应有远程 url(...) 资源')
    assert.ok(!/^\s*import\s.+\bfrom\s+['"]/m.test(html), '内联脚本不应含 import ... from')
    assert.ok(!/^\s*export\s+/m.test(html), '内联脚本不应含 export 声明')
  })

  it('内联脚本语法可编译，并包含核心控制台入口', () => {
    const m = html.match(/<script type="module">([\s\S]*?)<\/script>/)
    assert.ok(m, '缺少 <script type="module">')
    assert.doesNotThrow(() => new vm.Script(m[1]), '内联脚本存在语法错误')
    assert.ok(html.includes('connectForm'), '应有连接表单')
    assert.ok(html.includes("#u="), '说明里应写 #u= 入口')
    assert.ok(html.includes('location.hash'), '应读取 location.hash')
    assert.ok(html.includes('client.save('), '应有保存调用')
    assert.ok(html.includes('previewOverlay'), '应有预览弹层')
    assert.ok(html.includes('previewImage') && html.includes('previewVideo') && html.includes('previewText'), '应支持图片 / 视频 / 文本预览元素')
    assert.ok(html.includes('c.open('), '预览应通过 SDK open 流读取')
    assert.ok(html.includes('x.chunk.manifest') && html.includes('x.chunk.open'), '应包含 chunk.v1 分块读取支持')
    assert.ok(html.includes('supportsChunks') && html.includes('分块'), '控制台应识别并展示分块模式')
    assert.ok(html.includes('sha-copy') && html.includes('点击复制完整 sha256'), '应展示完整 sha256 并支持点击复制')
    assert.ok(!html.includes('复制 sha'), '不应保留单独的复制 sha 按钮')
    assert.ok(!html.includes('share set'), '控制台说明不应再出现已删除的 share set 命令')
  })

  it('全部 $("id") 引用都能在页面中找到对应元素，且不使用 innerHTML 写远端数据', () => {
    const ids = new Set(Array.from(html.matchAll(/\bid="([^"]+)"/g), (m) => m[1]))
    const referenced = new Set(Array.from(html.matchAll(/\$\('([^']+)'\)/g), (m) => m[1]))
    assert.ok(referenced.size > 10, 'UI 元素引用数量异常')
    for (const id of referenced) {
      assert.ok(ids.has(id), `脚本引用了不存在的元素 id="${id}"`)
    }
    assert.ok(!/\.innerHTML\s*=/.test(html), '不应用 innerHTML 写入远端数据（XSS）')
    assert.ok(!/\binsertAdjacentHTML\b/.test(html), '不应用 insertAdjacentHTML 写入远端数据')
  })
})