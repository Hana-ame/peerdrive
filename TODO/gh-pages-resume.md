# TODO：GH Pages 断点续传（P1）

状态：待办，未实现。P0 已实现的是 **单块缓冲 + 当前块自动重试**（`ChunkBodyReader`），不是真正的断点续传。

## P0 已覆盖的边界

- 同一条 RPC 连接内，单个 1 MiB 块读取超时、截断、流重置或块 sha256 不符时，自动重试当前 `idx`（默认最多 3 次尝试，退避 300ms / 600ms，块空闲超时 30s）。
- 整块校验通过后才交给 `saveStream` 写入，坏字节不会写进可提交文件。
- 整条 WebRTC DataChannel 断开（`rpc.closed === true`）或刷新/重开页面时仍会失败；点“重试”从 0 开始。
- 相关实现：`web/sdk/index.js`（`ChunkBodyReader`）、`web/console-pages/index.html`（由 `node web/console-pages/build.mjs` 内联）。

## P1a：同页面内整条连接断线续传

目标：下载中途 WebRTC / 信令断掉后，页面不刷新、用户不重新选文件，自动重连并接着写当前文件。

需要改动的点：

1. **重连能力**：`Client`（`web/sdk/index.js`）增加可重连流程：用原邀请重新 `connect()` → `hello` → `share()`；确认目标 entry 的 `sha`/`size` 未变（变了就放弃旧进度）。
2. **续传读取**：`ChunkBodyReader` 支持从「已完成的块索引 / 字节偏移」继续；重连后换用新 `rpc`，跳过已通过校验的块，继续读下一块（不能回退到 `blob.open(off)` 而丢掉块级校验，或明确接受降级）。
3. **保存器支持**：当前 `saveStream`（`web/sdk/save.js`）在 `body.read()` 抛错时会 `writable.abort()` 并丢弃 FSA 临时文件。需要改成：
   - 可中断但不 abort 的 `writable` 生命周期，或由 `saveStream` 接受 `resume` 回调在重连成功后继续写；
   - 整文件 `Sha256` 状态横跨重连保持（只累计已确认写入的字节）；
   - Blob 回退路径仍全量在内存，需要单独定义“保留已收 chunks + 重连续写”。
4. **UI 状态**（`web/console-pages/index.html`）：显示“连接中断，正在重连（第 N 次）/ 已续传 X%”；提供取消按钮；用户主动切节点/关闭页面时停止重连。
5. **测试**：伪造 DataChannel 断开 → 重连 → 验证只重拉未完成块、最终文件 sha 一致；验证 entry 变化/重连超时/用户取消的失败路径。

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