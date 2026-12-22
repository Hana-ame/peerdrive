# TODO：GH Pages 断点续传（P1）

状态：**P1a（同页面内整条连接断线续传）与 P1b（刷新/重开浏览器续传，路线 A）均已实现**；路线 B 未做（明确不做）。

## P0 已覆盖的边界

- 同一条 RPC 连接内，单个 1 MiB 块读取超时、截断、流重置或块 sha256 不符时，自动重试当前 `idx`（默认最多 3 次尝试，退避 300ms / 600ms，块空闲超时 30s）。
- 整块校验通过后才交给保存层，坏字节不会写进可提交文件。
- 相关实现：`web/sdk/index.js`（`ChunkBodyReader`）、`web/console-pages/index.html`（由 `node web/console-pages/build.mjs` 内联）。

## P1a：同页面内整条连接断线续传（已实现）

- `Client.reconnect()`：用原 invite 重新 `connect()` → `hello` → `share.get()`，成功后把新传输层换到当前 `Client`；默认最多 3 次、退避基数 500ms（`reconnectAttempts` / `reconnectBaseMs` 可调，0 为禁用）。
- `Client._resumableBody()`：块模式记录下一个未确认块索引并在重连后以 `ChunkBodyReader(..., {startIndex})` 续读；blob 模式记录已交付字节偏移，重连后用 `blob.open(off)` 续读。重连后核对 entry 的 `sha`/`size`，变了抛 `ERR_ENTRY_CHANGED`。
- 仅支持 `save()` 直接保存路径；P1b 暂存路径同样复用 `_resumableBody`（初始偏移来自暂存 checkpoint）。
- 进度事件：`phase:'reconnect'`（含 `attempt` / `maxAttempts` / `done` / `total`）；控制台显示“重连中”状态与“已续传 X / Y · 正在重连（第 N/M 次）…”，断开/切换节点会关闭 Client 并停止重连。
- 测试：`web/sdk/client.test.mjs` 覆盖断线重连续传（第 0 块只拉 1 次）与 entry 变化失败路径。

## P1b：刷新页面 / 重开浏览器后续传（路线 A 已实现）

目标：关闭页面、刷新或浏览器重启后，仍能从已保存的字节继续。

实现（2026-12-23，路线 A）：

- 存储：`web/sdk/resume.js` 的 `createResumeStore()` → `OpfsResumeStore`。IndexedDB 库 `p2pdrive-resume` 的 `tasks` store 保存任务元数据 `{id, inviteKey, key, collection, path, sha, size, name, mode, chunkSize, chunkCount, done, state:'downloading'|'complete', updatedAt, partName}`；`inviteKey` 由 `nodeId|signal` 哈希，不保存 token。OPFS 目录 `p2pdrive-resume/` 保存 `<taskId>.part`。
- 写入：内联 Worker（Blob URL）用 `navigator.storage.getDirectory()` + `createSyncAccessHandle()` 顺序按偏移写 `.part` 并 `flush()`；`stageToPart()` 每写一块/片段后更新 IndexedDB `done` checkpoint，完成时重新读取 `.part` 计算整文件 sha256，不符则清理 `.part` + 元数据并抛 `ERR_SHA_MISMATCH`。
- 续传：`Client.save(path, {resume:true})` 只有浏览器支持 OPFS + IndexedDB + Worker 时走暂存；发现同 `collection/path`、同 `sha`/`size` 的 `downloading` 任务时校验 `done` 与 part 大小/偏移，chunk 模式从 `startIndex = done / chunkSize` 续读 `x.chunk.manifest` + `ChunkBodyReader`，blob 模式从 `done` 调 `blob.open`；entry 的 sha/size 变化时丢弃旧暂存从头开始；缓存缺失/偏移不合法同样丢弃重来。
- 保存到用户文件：`complete` 任务不会自动写盘（`showSaveFilePicker` 必须在用户手势内）；控制台显示“待保存”，点击“保存文件”调用 `Client.exportPending(path)` → `exportStaged()`，用 `showSaveFilePicker` 按 1 MiB 流式拷贝，或 Blob 下载回退；导出成功才删除 `.part` 与元数据；用户取消保存选择器保留暂存。
- 控制台 UI：连接并 `share()` 后调用 `Client.listPending()` 恢复“待续传 / 待保存”任务；行按钮分别显示“继续下载 / 保存文件”；传输记录支持“删除暂存”；`saveMode` 提示浏览器是否启用刷新续传。
- 回退：不支持 OPFS 同步句柄/Worker/IndexedDB 时 `save()` 自动回退原有直接保存（FSA 流式或 Blob），不破坏旧浏览器。
- 测试：`web/sdk/client.test.mjs` 的 `client/resume（P1b 刷新后续传）` 用内存 store 覆盖：中断后新 Client 发现任务并只拉未完成块、完整任务刷新后直接导出不重拉、blob 模式暂存、entry sha 变化清旧暂存、`deletePending` 清理；`web/sdk/console-pages.test.mjs` 校验单文件内联 SDK 与约束。

明确不做 / 不解决：

- 路线 B（IndexedDB 保存 `FileSystemFileHandle` + `keepExistingData` 续写）未实现。
- 暂存期间占 OPFS + 导出目标双份磁盘；不做 LRU 自动清理，提供“删除暂存”与导出成功后自动清理。
- Safari / Firefox / 手机端没有 `showSaveFilePicker` 或 OPFS 同步句柄支持不完整时回退直接保存；Blob 回退仍需要把全文件攒在内存里，大文件 OOM 风险仍在。

## 验收标准（P1）

- 同页面断线：重连后续传，不重复拉已完成块，最终整文件 sha256 通过。
- 刷新续传：重新打开页面并连接同一邀请后能发现上次未完成的下载，继续时从 `.part` 断点续传并最终校验；已完成任务可直接保存文件。
- 连接断开、重连失败、文件已变化、用户取消都有确定状态，不留下无法回收的临时文件或定时器（用户可通过“删除暂存”清理未完成任务）。

## 相关文件

- `web/sdk/index.js` — `Client`、`ChunkBodyReader`、`reconnect`、`_resumableBody`、`_saveStaged`、`listPending/exportPending/deletePending`
- `web/sdk/resume.js` — P1b OPFS `.part` + IndexedDB store、`stageToPart`、`exportStaged`
- `web/sdk/save.js` — FSA / Blob 保存逻辑
- `web/sdk/rpc.js` — 连接关闭与 range 读取
- `web/sdk/client.test.mjs` — P1a/P1b 测试
- `web/console-pages/index.html` — 下载状态、待续传/待保存 UI、删除暂存（`node web/console-pages/build.mjs` 内联 SDK）
- `docs/adr/003-mvp1-chunking.md` — chunk.v1 协议与边界