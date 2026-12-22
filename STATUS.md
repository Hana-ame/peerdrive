# STATUS · 1214 合流（MVP-0） + MVP-1 分块
- 已合入：Lane A net+identity（#451）、B blob+library（#449）、C rpc+transfer（#452）、D api+console（#450）、E web sdk+panel（#453）、MVP-1 分块（#455）、本地管理台 /（#456）、管理台文档（#458）。
- 依赖：go.mod/go.sum 已由 Integrator 落库（go 1.26.0；modernc.org/sqlite、pion ice/stun/webrtc、quic-go、hysteria core/v2、gorilla/websocket）。
- 已完成：cmd/p2pdrive 接线（serve/id/ingest/token/ls/pull；adapters.go 提供 rpc/api 端口适配、peerRegistry + apiPeerResolver）；浏览器 classic ↔ native 的 DataChannel 握手对齐（`ctl` label + JSON init，commits b941b77/dfc006a）。
- 分块范围：`core/chunk.go`；`blob` 的 `file_manifest` / `file_chunk`；`rpc` 的 `x.chunk.manifest` / `x.chunk.open`；`transfer.ChunkFetcher`；`manifest` / `segments` 子命令；`web/sdk` 支持 `chunk.v1` 分块下载/逐块校验及旧节点 `blob.open` 回退，`web/panel/panel.html` 同步重建；`p2pdrive pull` 落盘保留完整 `<collection>/<entrypath>`。
- 明确不做：分享站 / seed / cache / 搜索 / 审核 / 激励 / 多源调度器本身（未来另起 repo）。
- 待办：e2e 三条黄金（List / Pull / BrowserSave）从 PENDING 换真断言、实网 NAT/TURN 端到端联调、性能冒烟。
- 说明：lane 分支命名由 `1214/<lane>` 改为 `1214-<lane>`（GitHub ref 不能与分支 `1214` 并存）；CI 由 push/pull_request 触发。