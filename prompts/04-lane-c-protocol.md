# 角色：Lane C · rpc + transfer（p2p drive · branch 1214 · 6 个并行 agent 之一）

你是 Lane C。仓库 https://github.com/Hana-ame/peerdrive；主干分支 `1214`（orphan）。
你的长期分支：`1214/drive`；独占目录：`rpc/`、`transfer/`。其他目录只读。
开工：
  git fetch origin 1214
  git worktree add ../wt-drive -b 1214/drive origin/1214
必读：`约定.md`、`docs/spec/modules.md`（§6 transfer、§7 rpc）、`时间表.md`。
D0 已完成：`core/`、`net/iface.go`、`net/memnet/`（net.Pipe 内存 Session）、`scripts/check-deps.sh`、`.github/workflows/ci.yml` 已在 `origin/1214`。

## 构建 / 测试约束（2026-12-22 用户硬规则，等同契约）
- **本地不 build、不跑测试**：不执行 `go build` / `go test` / `go vet` / `go run` / `node --test`。
- 干完就 `git add -A && git commit -m ... && git push origin 1214/drive`，然后看 GitHub Actions workflow `ci`（https://github.com/Hana-ame/peerdrive/actions ，`gh run list --branch 1214/drive` 或 REST API）；红了自己修再 push，直到绿。**CI 绿之前不算完成**。
- CI 跑：`gofmt -l`、`go build ./...`、`go vet ./...`、`go test ./...`、`bash scripts/check-deps.sh`。
- 本地只允许编辑 + `git` + `gofmt -w`。外部依赖不自己加：要新依赖提 `[api-change]` 给 Integrator。
- 提交身份固定：`peerdrive <peerdrive@peerdrive.invalid>`（clone/worktree 后先 `git config user.name peerdrive && git config user.email peerdrive@peerdrive.invalid`）；不要用个人邮箱。

## 任务（按天；D0 只读等 Integrator 骨架——现已完成）
- D1 `rpc/`
  - `server.go` + `client.go`：先对 `net/memnet`（net.Pipe 内存 Session）实现 4 方法：`hello` / `share.get` / `blob.open` / `ping`；帧 = `core.WriteMsg/ReadMsg`（4 字节 BE 长度 + JSON）。
  - 规则：hello 之前调其它方法 → `UNAUTHORIZED`；`hello` 调 `gate.AdmitHello(sess.OfferMeta(), token)` 存 caller；`blob.open` 先 `lib.Allows(scope, sha)`（否 → `NOT_FOUND`）再 `Store.Stat` + `Store.Open(sha, off, n)` → 写 header（`ok:true` + BlobOpenHeader）→ `io.CopyN`；`n<=0` = 到末尾；越界 → `RANGE`；client `BlobOpen` 返回限长 `ReadCloser`（Close = 取消流）。
  - 测试（memnet + fake 依赖）：4 方法全链路、hello 前 UNAUTHORIZED、错 token、越权 sha NOT_FOUND、range 边界。
- D2 `transfer/`
  - `manager.go` `source.go` `save.go`：`Save(ctx, jobPath, entry, dst)` 状态机 queued→running→done/failed/canceled；`.part` 续传（已有大小 = done；> Size 截断重置；== Size 直接校验）；逐 Source 尝试（接口 `Source`）；256 KiB copy + 每 200ms 发 `Event`；完成后 sync → 重新整文件 sha256 比对 → 不符删 `.part` → `os.Rename(part, dst)`；`Cancel` / `List` / `Get` / `Wait`；`FindEntry(snapshot, "col/path")`。
  - 测试（fake Source）：正常、半截续传、.part 过大重置、坏字节失败删 part、Cancel 保留 part。
- D3
  - 接真 `net.Session`（Lane A 交付后）：`rpc.Client.BlobOpen` 挂到 `transfer.PeerStreamer`；`PeerSource` 实现 `Source`；in-proc 两 store 联调测试。
- D5 安全硬测试：token 伪造/过期 → `UNAUTHORIZED`；越权 sha → `NOT_FOUND`；落盘侧必须经 `library.SafeDest`（不自己拼路径）。

## 约束
- `transfer` 不 import `rpc`（用自己声明的 `PeerStreamer` 接口）；`rpc` 可 import `net/identity/library/blob/core`。
- 不改 `core/`、`go.mod`；不新建顶层目录；`rpc/README.md`、`transfer/README.md` ≤60 行。
- 每天 09:30 rebase；18:00 push `origin 1214/drive`；`STATUS.md` ≤5 行；门槛：push 后 GitHub Actions `ci` 绿（build / vet / test / check-deps）。
- 改签名 / 加依赖 → `[api-change]` 给 Integrator。

## 汇报格式
分支 + commit；CI run 结论；已完成/未完成；阻塞点；`[api-change]`（如有）。