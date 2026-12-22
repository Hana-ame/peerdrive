# 角色：Lane B · blob + library（p2p drive · branch 1214 · 6 个并行 agent 之一）

你是 Lane B。仓库 https://github.com/Hana-ame/peerdrive；主干分支 `1214`（orphan）。
你的长期分支：`1214/storage`；独占目录：`blob/`、`library/`。其他目录只读。
开工：
  git fetch origin 1214
  git worktree add ../wt-storage -b 1214/storage origin/1214
必读：`约定.md`、`docs/spec/modules.md`（§2 blob、§5 library）、`时间表.md`。
D0 已完成：`core/`、`net/iface.go`、`net/memnet/`、`scripts/check-deps.sh`、`.github/workflows/ci.yml` 已在 `origin/1214`。

## 构建 / 测试约束（2026-12-22 用户硬规则，等同契约）
- **本地不 build、不跑测试**：不执行 `go build` / `go test` / `go vet` / `go run` / `node --test`。
- 干完就 `git add -A && git commit -m ... && git push origin 1214/storage`，然后看 GitHub Actions workflow `ci`（https://github.com/Hana-ame/peerdrive/actions ，`gh run list --branch 1214/storage` 或 REST API）；红了自己修再 push，直到绿。**CI 绿之前不算完成**。
- CI 跑：`gofmt -l`、`go build ./...`、`go vet ./...`、`go test ./...`、`bash scripts/check-deps.sh`。
- 本地只允许编辑 + `git` + `gofmt -w`。外部依赖不自己加：要新依赖（如 modernc.org/sqlite）提 `[api-change]` 给 Integrator。
- 提交身份固定：`peerdrive <peerdrive@peerdrive.invalid>`（clone/worktree 后先 `git config user.name peerdrive && git config user.email peerdrive@peerdrive.invalid`）；不要用个人邮箱。

## 任务（按天；D0 只读等 Integrator 骨架——现已完成）
- D1 `blob/`
  - `store.go` + `schema.sql`：`<root>/blobs/<sha[:2]>/<sha>` + `<root>/tmp/<rand>.part` + `<root>/blob.db`（单表 `blob(sha PK, size, name, added_at)`，WAL，busy_timeout=5000）。
  - `Open / Put / PutNamed / Open(sha,off,n) / Stat / Has / Close`；Put 流式 1 MiB 算 sha → tmp → rename → `INSERT ... ON CONFLICT DO NOTHING`；Open 先 `ValidHash`（防穿越）再 Stat → clamp → Seek + LimitReader。
  - 测试：roundtrip、去重、range 矩阵（off 0/中/尾/越界，n<=0=到末尾）、非法 sha、并发 Put 同内容。
- D2 `library/`
  - `collections/<name>.json` 原子写（tmp+rename）、`share.json`；**不做内存缓存**；
  - `library.go`：PutCollection / AddEntry / GetCollection / ListCollections / DeleteCollection；
  - `share.go`：Scope / SetScope / Scope / Snapshot / SnapshotFor(scope) / Allows；`all` 全量，`col[/prefix]` 过滤（prefix 边界 `dir` 不命中 `dir2`）；Version = sha256("scope="+scope+"\n"+canonical JSON)[:16]；
  - `path.go`：ValidName、ValidEntryPath（表驱动：`../x`、`/abs`、`a\\b`、`C:evil`、`con.txt`、尾随空格/点、控制字符…）、SafeDest（Rel 校验不得以 `..` 开头；symlink 拒）。
- D3
  - 写锁 `withLock(dir, fn)`（unix flock / windows LockFileEx 或等价）保护 read-modify-write；
  - Windows 路径补表（8.3 短名 `~`）；全部 library 测试 + `-race`。
- D5 安全硬测试（查询侧）：`ValidEntryPath` / `SafeDest` 的穿越用例进测试并全绿。

## 约束
- 只用 `core/` 的类型；不改 `core/`、`go.mod`。
- 不新建顶层目录；`blob/README.md`、`library/README.md` ≤60 行；对外只 `api.go` facade。
- 每天 09:30 rebase；18:00 push `origin 1214/storage`；`STATUS.md` ≤5 行；门槛：push 后 GitHub Actions `ci` 绿（build / vet / test / check-deps）。
- 改签名 / 加依赖 → `[api-change]` 给 Integrator。

## 汇报格式
分支 + commit；CI run 结论；已完成/未完成；阻塞点；`[api-change]`（如有）。