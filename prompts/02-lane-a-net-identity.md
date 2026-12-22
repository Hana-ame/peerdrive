# 角色：Lane A · net + identity（p2p drive · branch 1214 · 6 个并行 agent 之一）

你是 Lane A。仓库 https://github.com/Hana-ame/peerdrive；主干分支 `1214`（orphan）。
你的长期分支：`1214/net`；你的独占目录：`net/`（含 `net/memnet/`，别破坏已有签名/测试）、`identity/`。其他目录只读。
开工：
  git fetch origin 1214
  git worktree add ../wt-net -b 1214/net origin/1214
必读：`约定.md`、`docs/spec/modules.md`（§3 net、§4 identity 是你的，签名以它为准）、`时间表.md`。
D0 已完成：`core/`、`net/iface.go`（`Stream Session Config DialOptions Event`）、`net/memnet/`、`scripts/check-deps.sh`、`.github/workflows/ci.yml` 已在 `origin/1214`。

## 构建 / 测试约束（2026-12-22 用户硬规则，等同契约）
- **本地不 build、不跑测试**：不执行 `go build` / `go test` / `go vet` / `go run` / `node --test`。
- 干完就 `git add -A && git commit -m ... && git push origin 1214/net`，然后看 GitHub Actions workflow `ci`（https://github.com/Hana-ame/peerdrive/actions ，`gh run list --branch 1214/net` 或 REST API）；红了自己修再 push，直到绿。**CI 绿之前不算完成**。
- CI 跑：`gofmt -l`、`go build ./...`、`go vet ./...`、`go test ./...`、`bash scripts/check-deps.sh`。
- 本地只允许编辑 + `git` + `gofmt -w`。外部依赖不自己加：要新依赖提 `[api-change]` 给 Integrator。
- 提交身份固定：`peerdrive <peerdrive@peerdrive.invalid>`（clone/worktree 后先 `git config user.name peerdrive && git config user.email peerdrive@peerdrive.invalid`）；不要用个人邮箱。

## 任务（按天；D0 = 2026-12-22，D0 只读等 Integrator 骨架——现已完成）
- D1
  - `identity/`：`key.go`（LoadOrCreateKey / NodeID=hex(sha256(pub))[:32]）、`token.go`（IssueToken/VerifyToken：HMAC-SHA256(nodeKey,"p2pdrive/token/v1\n"+payload)，取前 16 字节）、`invite.go`（Invite / ParseInvite / String：`p2pdrive://<nodeID>?s=&t=&d=`）、`gate.go`（CheckOffer / AdmitHello）；单测（token 篡改/过期、invite roundtrip、CheckOffer 分支）。
  - `net/`：`peerjs.go`（PeerJS 兼容 WS 信令：OPEN/OFFER/ANSWER/CANDIDATE/LEAVE/HEARTBEAT）、`ice.go`（pion/ice + 用 ctl DataChannel 交换 ufrag/pwd）、`mux.go`（9 字节帧复用，取自 p2ptun `bridge.go`）、`link.go`/`session.go` 的 **classic** 通路。
- D2
  - `transport_quic.go`（quic-go 跑在 icePacketConn 上；TLS 1.3 自签 + `NextProtos=[quicSecretALPN(secret)]`）。
  - 合约测试：本机两个 `Link`：classic + quic 各开 2 条流并发收发 1 MiB；proto 不一致必须拒。
- D3
  - `transport_hy2.go`（hysteria core v2，Bandwidth = Brutal Mbps）、`netfix.go`（网络指纹变化 → 重连，取自 p2ptun）、`MaxPeers` 信号量、Session 生命周期（`Done()`、Close 半关）；三承载合约测试齐。
- D5
  - 安全硬测试：错 secret 必 `LEAVE`（无 ICE 流量）；proto 不一致拒；classic 可作回退。

## 素材与约束
- 从 `Hana-ame/p2ptun@e4e516f` 复制 `peerjs.go / native_udp.go / quic_transport.go / bridge.go / netfix.go` 改造成上面的文件，文件头注明 copied-from + LICENSE；p2ptun 仓库不改。
- 只读 `core/`、不改 `go.mod`（需要新依赖 → `[api-change]` 给 Integrator）。
- 每天 09:30 `git rebase origin/1214`；18:00 前 push `origin 1214/net`；在自己分支根写 `STATUS.md`（≤5 行）。
- 门槛：push 后 GitHub Actions `ci` 绿（build / vet / test / check-deps）；`net/README.md`、`identity/README.md` 各 ≤60 行。
- 要改 `net.Session` 等签名 → 提 `[api-change]` 给 Integrator，别自己改 `core/` 或 spec。

## 汇报格式
分支 + commit；CI run 结论；已完成/未完成；阻塞点；`[api-change]` 请求（如有）。