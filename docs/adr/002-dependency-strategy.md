# ADR-002：依赖策略 —— go.mod 最小化 + CI `go mod tidy` 兜底

- 日期：2026-12-22
- 状态：已采纳
- 相关：`.github/workflows/ci.yml`（`deps (go mod tidy)` step）、`go.mod`、`约定.md` §9、`时间表.md` §1

## 背景

- 本地不 build（ADR-001），D0 没法在本地跑 `go build` / `go test` 来生成 `go.sum`：所以 D0 的 `go.mod` 只有 `module github.com/Hana-ame/peerdrive` + `go 1.22`，没有 require / go.sum。
- lane 很快就 import 外部包：Lane A（`pion/ice/v4`、`pion/webrtc/v4`、`quic-go`、hysteria core v2、`gorilla/websocket`），Lane B / D（`modernc.org/sqlite`）。
- `go.mod` 没有 require 时 `go build ./...` 会直接红（`no required module provides package ...`），lane 会被卡死。

## 决定

1. `ci.yml` 的每个 Go job 在 build 之前先跑 `go mod tidy`（在 CI 工作区按需补 require + go.sum，**不回写仓库**）→ lane 只管写 import，CI 能过。
2. `go.mod` / `go.sum` 仍**只有 Integrator 能改**；合流窗里若 CI 的 `deps` 步显示 go.mod/go.sum 有 diff，由 Integrator 把 CI 算出的版本落库（或本地仅跑 `go mod tidy` 生成，不编译）。
3. 依赖清单保持最小：只允许 `约定.md` §6 / `时间表.md` 点名的 6 个库；新增其他库必须 `[api-change]` + 新 ADR。
4. 不引 ORM / 日志库 / 框架；`core` 仍只 stdlib。

## 后果

- lane 不会因为 go.mod 缺 require 被 CI 卡住；"go.mod 漂移"由 Integrator 在合流窗收敛。
- `go.sum` 落库前由 CI 每次现算（setup-go 用 `stable`，网络可用）。
- 若某依赖要求更高 Go 版本，`go mod tidy` 可能自动上抬 go.mod 的 `go` 指令——以 CI 输出为准，由 Integrator 提交。