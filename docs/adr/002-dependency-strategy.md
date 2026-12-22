# ADR-002：依赖策略 —— go.mod 显式锁定 + CI `go mod tidy` 检查

- 日期：2026-12-22（2026-12-23 按现状更新）
- 状态：已采纳
- 相关：`.github/workflows/ci.yml`、`go.mod`、`go.sum`、`约定.md` §9

## 背景

- 本地不 build（ADR-001），并行开发期间 `go.mod` 需要由单一角色维护，避免各 lane 冲突。
- 外部依赖集中在 `net`（pion ice/stun/webrtc、quic-go、hysteria core/v2、gorilla/websocket）与 `blob`（modernc.org/sqlite）。

## 决定

1. `go.mod` / `go.sum` 由 Integrator 统一落库，当前为 `go 1.26.0`，直接 `require` 上述 7 个直接依赖（其余为间接依赖）。
2. CI 的 Go job 在 build 前运行 `go mod tidy` 并检查工作区 diff；若依赖声明不完整或不 tidy，CI 失败，由提交者补齐后重新推送（不在 CI 工作区回写仓库）。
3. 不引 ORM / 日志库 / DI 框架；`core` 只 import 标准库；新依赖需要单独说明理由。
4. 依赖版本以仓库中的 `go.mod` / `go.sum` 为准，不以文档中的历史描述为准。

## 后果

- 本地不需要也不能通过 `go build` 生成 `go.sum`；依赖验证以 CI 的 tidy 检查结果为准。
- `go mod tidy` 可能因新依赖要求上抬 `go` 指令；以 CI 输出为准提交。
- `go.mod` 中出现的间接依赖（例如 `pion/turn`）只是依赖树带进来的模块，不代表项目启用了对应能力；当前 ICE 明确只配置 STUN，无 TURN 支持。