# STATUS · 1214 合流（MVP-0）
- 已合入：Lane A net+identity（#451）、B blob+library（#449）、C rpc+transfer（#452）、D api+console（#450）、E web sdk+panel（#453）。
- 依赖：go.mod/go.sum 已由 Integrator 落库（go 1.26.0；modernc.org/sqlite、pion ice/stun/webrtc、quic-go、hysteria core/v2、gorilla/websocket）。
- 已完成：cmd/p2pdrive 接线（serve/id/ingest/share/token/ls/pull；adapters.go 提供 rpc/api 端口适配、peerRegistry + apiPeerResolver）；浏览器 classic ↔ native 的 DataChannel 握手对齐（`ctl` label + JSON init，commits b941b77/dfc006a）。
- 待办：e2e 三条黄金从 PENDING 换真断言、实网 NAT/TURN 端到端联调、性能冒烟。
- 说明：lane 分支命名由 `1214/<lane>` 改为 `1214-<lane>`（GitHub ref 不能与分支 `1214` 并存）；CI 由 PR pull_request 触发。