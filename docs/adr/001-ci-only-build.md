# ADR-001：本地不 build，编译 / 测试全部走 GitHub Actions

- 日期：2026-12-22
- 状态：已采纳（用户约束）
- 相关：`约定.md` §9、`时间表.md` §1 / §5、`.github/workflows/ci.yml`

## 背景

用户 2026-12-22 约束：**本地不要 build，全都使用 GitHub Actions 进行 CI 测试**。
6 个 agent 并行开发，各执行的机器环境不保证有统一 Go 版本；需要一个唯一、可信的验证面。

## 决定

- 本地不执行 `go build` / `go test` / `go vet` / `go run` / `node --test`，也不本地起服务跑 e2e。
- 唯一验证入口：push 到 `1214` 或 `1214/**` 触发 workflow `ci`，三个 job：
  - `go`：deps(`go mod tidy`) → gofmt → `go build ./...` → `go vet ./...` → `go test ./...` → `bash scripts/check-deps.sh`
  - `web`：存在 `web/sdk/*.test.mjs` 时 `node --test web/sdk`
  - `e2e`：`bash scripts/e2e.sh`（三条黄金 List / Pull / BrowserSave 真断言）+ `bash scripts/smoke-perf.sh`（32 MiB 回环吞吐冒烟）
- 本地只允许：编辑文件、`git` 操作、`gofmt -w`（格式化不是 build）。
- "CI 未绿不算完成、不合流"：lane 分支自己的 push 触发 `ci`，红了修到绿再汇报。

## 后果

- 每次验证需等 Actions 排队 + 运行（约 30–90s）；小步多 push 优于大步。
- 合流 / 验收以对应 commit 的 `ci` run 结论为准（`gh run list --branch …` 或 GitHub Actions 页面）。
- 需要"跑 Go 程序"的工具（代码生成、e2e）统一放 CI job 里执行。

## 否决的备选

- 本地 `go build` 自检后 push —— 违反用户约束，且各执行环境 Go 版本不一致。
- 只靠 pre-commit hook —— 只做 gofmt，不做编译与测试。