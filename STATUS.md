# STATUS · 1214 合流（MVP-0） + MVP-1 分块
- 已合入：Lane A net+identity（#451）、B blob+library（#449）、C rpc+transfer（#452）、D api+console（#450）、E web sdk+panel（#453）、MVP-1 分块（#455）、本地管理台 /（#456）、管理台文档（#458）。
- 依赖：go.mod/go.sum 已由 Integrator 落库（go 1.26.0；modernc.org/sqlite、pion ice/stun/webrtc、quic-go、hysteria core/v2、gorilla/websocket）。
- 已完成：cmd/p2pdrive 接线（serve/id/ingest/token/ls/pull；adapters.go 提供 rpc/api 端口适配、peerRegistry + apiPeerResolver）；浏览器 classic ↔ native 的 DataChannel 握手对齐（`ctl` label + JSON init，commits b941b77/dfc006a）。
- 分块范围：`core/chunk.go`；`blob` 的 `file_manifest` / `file_chunk`；`rpc` 的 `x.chunk.manifest` / `x.chunk.open`；`transfer.ChunkFetcher`（`Manager` 已接入：对端声明 `chunk.v1` 时 `pull` 与本地管理台 transfer 优先并发分块，旧对端回退 `blob.open`）；`manifest` / `segments` 子命令；`web/sdk` 支持 `chunk.v1` 分块下载/逐块校验及旧节点 `blob.open` 回退，`web/panel/panel.html` 同步重建；`p2pdrive pull` 落盘保留完整 `<collection>/<entrypath>`。
- e2e（branch `1214-native-chunk`）：`scripts/e2e.sh` 三条黄金已换真断言——List（真实 `ls --json` 校验 sha/size）、Pull（2.5 MiB 分块 + `.part.state` 位图续传 + 整文件 sha）、BrowserSave（真实 headless Chrome + `web/sdk` 保存并独立校验 sha）；CI 运行全绿。另有 `scripts/smoke-perf.sh` 性能冒烟输出吞吐读数。
- Pages 控制台（branch `1214-web-console`）：同页面断线自动重连续传（P1a）已实现并通过 CI；P1b（刷新页面后续传）仍待办。
- 明确不做：分享站 / seed / cache / 搜索 / 审核 / 激励 / 多源调度器本身（未来另起 repo）。
- 待办：实网 NAT 穿透端到端联调（当前仅配置 STUN，无 TURN 中转支持；需要真实公网环境）。
- 说明：lane 分支命名由 `1214/<lane>` 改为 `1214-<lane>`（GitHub ref 不能与分支 `1214` 并存）；CI 由 push/pull_request 触发。