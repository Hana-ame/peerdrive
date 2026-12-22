# Lane A · net + identity — STATUS
分支 `1214-net`（`1214/net` 与主干 `1214` git ref 前缀冲突，建不出来）；基于 origin/1214 @ 5e44490。
完成：identity/（key/token/invite/gate + 20 测试）；net/（peerjs/ice/mux/link/session/quic/hy2/netfix + 合约测试 + README）。
阻塞：[api-change] go.mod 缺外部依赖（websocket、pion ice/stun/webrtc、quic-go、hysteria core/v2）且 go 指令需 ≥1.26.0 → 本分支 CI build 红，待 Integrator 合 go.mod+go.sum 后 rebase 转绿。
未验证：hy2 合约测试（CI 上首跑）；本地禁 build/test，正确性只由 CI 判定。