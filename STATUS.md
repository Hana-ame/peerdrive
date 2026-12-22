# STATUS · 1214 合流（MVP-0）
- 已合入：Lane A net+identity（#451）、B blob+library（#449）、C rpc+transfer（#452）、D api+console（#450）、E web sdk+panel（#453）。
- 依赖：go.mod/go.sum 已由 Integrator 落库（go 1.26.0；modernc.org/sqlite、pion ice/stun/webrtc、quic-go、hysteria core/v2、gorilla/websocket）。
- 待办：cmd/p2pdrive 接线（api/rpc/transfer/blob/library/identity/net adapters）、e2e 三条黄金从 PENDING 换真断言、rpc/api 的 [api-change] 端口类型对齐。
- 说明：lane 分支命名由 `1214/<lane>` 改为 `1214-<lane>`（GitHub ref 不能与分支 `1214` 并存）；CI 由 PR pull_request 触发。