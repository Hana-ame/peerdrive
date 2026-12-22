# TODO：GH Pages 断点续传（P1）

状态：**P1a（同页面内整条连接断线续传）已实现**；P1b（刷新/重开浏览器续传）仍待办。

## P0 已覆盖的边界

- 同一条 RPC 连接内，单个 1 MiB 块读取超时、截断、流重置或块 sha256 不符时，自动重试当前 `idx`（默认最多 3 次尝试，退避 300ms / 600ms，块空闲超时 30s）。
- 整块校验通过后才交给 `saveStream` 写入，坏字节不会写进可提交文件。
- 相关实现：`web/sdk/index.js`（`ChunkBodyReader`）、`web/console-pages/index.html`（由 `node web/console-pages/build.mjs` 内联）。

## P1a：同页面内整条连接断线续传（已实现）

实现方式（2026-12-23）：

- `Client.reconnect()`：用原 invite 重新 `connect()` → `hello` → `share.get()`，成功后把新传输层换到当前 `Client`；默认最多 3 次、退避基数 500ms（`reconnectAttempts` / `reconnectBaseMs` 可调，0 为禁用）。
- `Client._resumableBody()`：给 `saveStream` 套一层可续传 body。块模式记录下一个未确认块索引并在重连后以 `ChunkBodyReader(..., {startIndex})` 续读；blob 模式记录已交付字节偏移，重连后用 `blob.open(off)` 续读。重连后核对 entry 的 `sha`/`size`，变了抛 `ERR_ENTRY_CHANGED`。
- 因为断线在 body 层内部消化，`saveStream` 看不到异常：FSA 的 `writable` 不会被 `abort()`，增量 `Sha256` 与已写字节跨重连保持；Blob 回退的已收 chunks 也保留在内存中。
- 进度事件：`phase:'reconnect'`（含 `attempt` / `maxAttempts` / `done` / `total`）；控制台显示“重连中”状态与“已续传 X / Y · 正在重连（第 N/M 次）…”，断开/切换节点会关闭 Client 并停止重连。
- 测试：`web/sdk/client.test.mjs` 增加断线重连续传（第 0 块只拉 1 次）与 entry 变化失败路径；单块缓冲/重试测试保持通过。

## P1b：刷新页面 / 重开浏览器后续传（可选，复杂度更高）

目标：关闭页面、刷新或浏览器重启后，仍能从已保存的字节继续。

两种路线：

- **路线 A：OPFS `.part` + IndexedDB 元数据（推荐，但占双倍磁盘）**
  - 元数据：`{inviteKey, collection, path, sha, size, chunkSize, chunkCount, bitmap, name, updatedAt}`；
  - 在 Worker 用 OPFS `createSyncAccessHandle` 按块偏移写 `.part`，每块校验通过后更新位图（写临时文件 + 原子 rename 或 IndexedDB 事务）；
  - 完成后通过 `showSaveFilePicker` 流式拷贝到用户文件（这会临时占用 OPFS + 目标文件两份空间），或提供“打开/导出”动作；
  - 需要处理配额、清理策略（LRU / 手动清理）、Safari/Firefox 对 OPFS 同步句柄支持差异。
- **路线 B：IndexedDB 保存 `FileSystemFileHandle` + `keepExistingData`（Chromium 优先）**
  - 重开页面后 `queryPermission` / `requestPermission`，用 `createWritable({ keepExistingData: true })` + `seek(done)` 接着写；
  - 受浏览器权限模型和 FSA 临时 swap 文件语义限制，跨浏览器一致性较差。

明确不解决：Safari / Firefox / 手机端没有 `showSaveFilePicker` 时的 Blob 回退仍需要把全文件攒在内存里（或另做 Service Worker 流式下载方案），大文件 OOM 风险仍在。

## 验收标准（P1）

- 同页面断线：重连后续传，不重复拉已完成块，最终整文件 sha256 通过。
- 刷新续传（若做 P1b）：重新打开页面后能发现上次未完成的下载，用户确认后从 `.part`/句柄续传并最终校验。
- 连接断开、重连失败、文件已变化、用户取消都有确定状态，不留下无法回收的临时文件或定时器。

## 相关文件

- `web/sdk/index.js` — `Client`、`ChunkBodyReader`
- `web/sdk/save.js` — FSA / Blob 保存逻辑
- `web/sdk/rpc.js` — 连接关闭与 range 读取
- `web/console-pages/index.html` — 下载状态与重试 UI
- `docs/adr/003-mvp1-chunking.md` — chunk.v1 协议与边界