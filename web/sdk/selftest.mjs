// selftest.mjs — CI 入口适配（web/sdk/package.json 的 "main" 指向本文件）。
//
// 背景：CI 的 web job（.github/workflows/ci.yml）跑的是 `node --test web/sdk`。
// Node 22 的 test runner 把位置参数当 glob：`web/sdk` 只匹配到目录本身（不递归），
// 于是把该目录当成一个「测试文件」执行子进程 `node web/sdk` —— 会落到 package.json 的 "main"。
// 本文件把同目录下全部 `*.test.mjs` 动态拉起，保证 CI 真的跑到了测试（而不是只加载 index.js）。
// 以后若把 CI 命令改成 `node --test 'web/sdk/*.test.mjs'`，本文件就不再被用到，可留可删。
import { readdirSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const files = readdirSync(here)
  .filter((f) => f.endsWith('.test.mjs'))
  .sort()
if (files.length === 0) throw new Error('selftest: no *.test.mjs found in ' + here)
for (const f of files) {
  await import(pathToFileURL(join(here, f)).href)
}