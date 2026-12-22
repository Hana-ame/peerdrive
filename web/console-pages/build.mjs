// build.mjs — inline web/sdk/*.js into web/console-pages/index.html (single-file, no runtime build).
// Usage (maintainer machine): node web/console-pages/build.mjs
// CI verifies index.html is byte-identical to bundleSdk() via web/sdk/console-pages.test.mjs.
import { readFileSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { bundleSdk, BEGIN_MARK, END_MARK } from '../panel/build.mjs'

export function buildConsolePage(pageDir) {
  const sdkDir = join(pageDir, '..', 'sdk')
  const pagePath = join(pageDir, 'index.html')
  const html = readFileSync(pagePath, 'utf8').replace(/\r\n/g, '\n')
  const i = html.indexOf(BEGIN_MARK)
  const j = html.indexOf(END_MARK)
  if (i < 0 || j < 0 || j < i) throw new Error('index.html: sdk markers not found')
  const next = html.slice(0, i) + bundleSdk(sdkDir) + html.slice(j + END_MARK.length)
  if (next !== html) writeFileSync(pagePath, next)
  return next !== html
}

const isMain = process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href
if (isMain) {
  const here = dirname(fileURLToPath(import.meta.url))
  const changed = buildConsolePage(here)
  console.log(changed ? 'index.html updated' : 'index.html up to date')
}