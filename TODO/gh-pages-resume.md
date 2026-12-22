# TODO：GH Pages 断点续传（P1）

状态：**P1a（同页面内整条连接断线续传）已实现**；**P1b（刷新/重开浏览器续传，路线 A：OPFS `.part` + IndexedDB 元数据）已实现**。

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

## P1b：刷新页面 / 重开浏览器后续传（已实现，路线 A）

实现方式（2026-12-23）：

- **存储**：`web/sdk/resume.js` 负责持久化续传。路线 A（推荐）落地为 **OPFS `.part` + IndexedDB 元数据**：
  - IndexedDB `p2pdrive-resume/downloads` 保存 `{inviteKey, collection, path, sha, size, chunkSize, chunkCount, bitmap, nextIndex, done, name, mode, partName, strategy:'opfs', updatedAt}`；`inviteKey` 是 invite 的 SHA-256，不存 token 明文。
  - 已收字节写入 OPFS `p2pdrive-parts/<partName>.part`。优先在 Worker 中用 `createSyncAccessHandle` 按偏移写并 `flush()`；Worker/同步句柄不可用时回退主线程 `createWritable({ keepExistingData: true })` + `seek` + `truncate`。
  - `chunk.v1` 模式每完成一块（`ChunkBodyReader` 已整块校验）就写入位图并更新 `nextIndex/done`；`blob.open` 回退模式按字节偏移写，按 256 KiB / 250ms 节流记录进度，失败时也会把已落盘进度写回。
- **恢复**：`Client.save()` 在 `opts.resume !== false` 时调用 `saveWithOpfsResume()`：
  - 发现同 `inviteKey + collection + path + sha + size` 的任务后，块模式按位图找第一个未完成块，校验并重算已完成块前缀的 SHA-256；`blob` 模式按 `done` 偏移重算前缀后从 `off=done` 用 `blob.open` 续读。
  - 若已有 `.part` 缺失/损坏（块 sha 或长度不符）则丢弃记录并从头重下；服务端不再支持 `chunk.v1` 时退化为 `blob` 偏移续传。
  - 校验整文件 sha256/size 通过后，先把 `.part` 当只读 body 交给原 `saveStream()` 流式拷贝到用户选定的目标文件（无 FSA 时仍是 Blob 回退），再删除 `.part` 和元数据。校验失败、`ERR_ENTRY_CHANGED`、用户取消（`AbortError`）会清理临时文件；网络失败/重连失败/配额不足保留 `.part` 与记录，供下次续传或手动丢弃。
- **控制台**：重新连接同一 invite 后自动列出“未完成的下载”面板（进度、块数、上次更新时间、继续下载/导出/丢弃）；传输记录新增“写入目标文件”阶段；`saveMode` 提示刷新后续传可用。
- **路线 B 说明**：`FileSystemFileHandle` + `keepExistingData` 未采用（FSA swap 文件在未 `close()` 时不提交，刷新续传语义跨浏览器不一致；路线 A 不触碰目标文件直到整文件校验通过）。
- **测试**：`web/sdk/resume.test.mjs` 覆盖块模式/字节模式续传、坏 `.part` 重置、最终 sha 失败清理、用户取消清理、entry 变化清理、list/discard；`web/sdk/client.test.mjs` 增加“重新连接后从 OPFS 续传 chunk.v1、不重复拉已完成块并校验落盘”的端到端用例。

### 路线 B（备选，暂未实现）

- IndexedDB 保存 `FileSystemFileHandle` + `createWritable({ keepExistingData: true })` + `seek(done)`；受权限模型与 FSA 临时 swap 文件语义限制（需要周期性 `close()` 才能把部分数据提交到目标文件，且未完成时可能污染目标文件），跨浏览器一致性较差。

明确不解决：Safari / Firefox / 手机端没有 `showSaveFilePicker` 时的 Blob 回退仍需要把全文件攒在内存里（或另做 Service Worker 流式下载方案），大文件 OOM 风险仍在。

## 验收标准（P1）

- 同页面断线：重连后续传，不重复拉已完成块，最终整文件 sha256 通过。
- 刷新续传：重新打开页面后能发现上次未完成的下载，用户确认后从 `.part` 续传并最终校验。
- 连接断开、重连失败、文件已变化、用户取消都有确定状态，不留下无法回收的临时文件或定时器。

## 相关文件

- `web/sdk/index.js` — `Client`、`ChunkBodyReader`
- `web/sdk/save.js` — FSA / Blob 保存逻辑
- `web/sdk/resume.js` — P1b OPFS `.part` + IndexedDB 元数据与续传状态机
- `web/sdk/rpc.js` — 连接关闭与 range 读取
- `web/console-pages/index.html` — 下载状态与重试 UI
- `docs/adr/003-mvp1-chunking.md` — chunk.v1 协议与边界