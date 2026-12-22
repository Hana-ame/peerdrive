// build.mjs — inline web/sdk/*.js into web/panel/panel.html (single-file panel, no build needed at runtime).
// Usage (maintainer machine): node web/panel/build.mjs
// CI does NOT run this build; web/sdk/panel.test.mjs verifies panel.html is byte-identical to bundleSdk().
import { readFileSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

// 依赖顺序：被依赖的在前。index.js 最后（它 re-export 前面的东西，re-export 行在打包时被剥掉）。
export const SDK_ORDER = [
  'errors.js',
  'sha256.js',
  'invite.js',
  'mux.js',
  'rpc.js',
  'signal.js',
  'rtc.js',
  'save.js',
  'resume.js',
  'index.js',
]
export const BEGIN_MARK = '// ==== sdk:begin ===='
export const END_MARK = '// ==== sdk:end ===='

// 单文件内联规则（sdk 内只用单行 import / 具名 export 声明，保证正则剥离可靠）：
//   1) 删掉 `import ...` 行        2) 删掉 `export { ... }` re-export 行
//   3) 行首 `export ` 前缀去掉（export class/function/const/async function）
export function stripModuleSyntax(source) {
  const out = []
  for (const line of String(source).replace(/\r\n/g, '\n').split('\n')) {
    if (/^import\s/.test(line)) continue
    if (/^export\s*\{/.test(line)) continue
    out.push(line.replace(/^export\s+/, ''))
  }
  return out.join('\n').replace(/\n+$/, '')
}

export function bundleSdk(sdkDir) {
  const parts = []
  for (const file of SDK_ORDER) {
    const src = readFileSync(join(sdkDir, file), 'utf8')
    parts.push(`// ---- web/sdk/${file} ----\n` + stripModuleSyntax(src))
  }
  return [BEGIN_MARK, ...parts, END_MARK].join('\n')
}

export function buildPanel(panelDir) {
  const sdkDir = join(panelDir, '..', 'sdk')
  const panelPath = join(panelDir, 'panel.html')
  const html = readFileSync(panelPath, 'utf8').replace(/\r\n/g, '\n')
  const i = html.indexOf(BEGIN_MARK)
  const j = html.indexOf(END_MARK)
  if (i < 0 || j < 0 || j < i) throw new Error('panel.html: sdk markers not found')
  const next = html.slice(0, i) + bundleSdk(sdkDir) + html.slice(j + END_MARK.length)
  if (next !== html) writeFileSync(panelPath, next)
  return next !== html
}

const isMain = process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href
if (isMain) {
  const here = dirname(fileURLToPath(import.meta.url))
  const changed = buildPanel(here)
  console.log(changed ? 'panel.html updated' : 'panel.html up to date')
}