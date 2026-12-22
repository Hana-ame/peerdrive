# STATUS · 1214 合流（MVP-0） + MVP-1 分块（1214-chunk）
- 已合入：Lane A net+identity（#451）、B blob+library（#449）、C rpc+transfer（#452）、D api+console（#450）、E web sdk+panel（#453）。
- 依赖：go.mod/go.sum 已由 Integrator 落库（go 1.26.0；modernc.org/sqlite、pion ice/stun/webrtc、quic-go、hysteria core/v2、gorilla/websocket）。
- 已完成：cmd/p2pdrive 接线（serve/id/ingest/token/ls/pull；adapters.go 提供 rpc/api 端口适配、peerRegistry + apiPeerResolver）；浏览器 classic ↔ native 的 DataChannel 握手对齐（`ctl` label + JSON init，commits b941b77/dfc006a）。
- 已合入 `1214`：MVP-1 节点原生分块（`1214-chunk`）、本地管理台根路径 `/` 与登录/cookie（`1214-console`）、GitHub Pages 只读控制台与 pull 保留合集名落盘（`1214-web-console`）。
- 分块范围：`core/chunk.go`；`blob` 的 `file_manifest` / `file_chunk`；`rpc` 的 `x.chunk.manifest` / `x.chunk.open`；`transfer.ChunkFetcher`；`manifest` / `segments` 子命令；`web/sdk` 与 GitHub Pages 控制台（`chunk.v1` 分块下载/预览 + 旧节点 `blob.open` 回退）。明确不做：分享站 / seed / cache / 搜索 / 审核 / 激励 / 多源调度器本身（未来另起 repo）。
- 待办：e2e 三条黄金从 PENDING 换真断言、实网 NAT/TURN 端到端联调、性能冒烟。
- 说明：lane 分支命名由 `1214/<lane>` 改为 `1214-<lane>`（GitHub ref 不能与分支 `1214` 并存）；CI 由 PR pull_request 触发。