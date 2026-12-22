# 角色：Lane E · web/sdk + panel（p2p drive · branch 1214 · 6 个并行 agent 之一）

你是 Lane E。仓库 https://github.com/Hana-ame/peerdrive；主干分支 `1214`（orphan）。
你的长期分支：`1214/web`；独占目录：`web/sdk/`、`web/panel/`（`web/console/` 归 Lane D，别碰）。其他目录只读。
开工：
  git fetch origin 1214
  git worktree add ../wt-web -b 1214/web origin/1214
必读：`约定.md`、`docs/spec/modules.md`（§9 web；wire 帧格式见 §1/§7 与 `docs/spec/wire.md`）、`时间表.md`。
D0 已完成：`core/`、`net/iface.go`、`net/memnet/`、`scripts/check-deps.sh`、`.github/workflows/ci.yml`（含 `web` job：有 `*.test.mjs` 时跑 `node --test web/sdk`）已在 `origin/1214`。

## 构建 / 测试约束（2026-12-22 用户硬规则，等同契约）
- **本地不 build、不跑测试**：不执行 `go build` / `go test` / `go vet` / `go run` / `node --test`。
- 干完就 `git add -A && git commit -m ... && git push origin 1214/web`，然后看 GitHub Actions workflow `ci`（https://github.com/Hana-ame/peerdrive/actions ，`gh run list --branch 1214/web` 或 REST API）；红了自己修再 push，直到绿。**CI 绿之前不算完成**。
- 测试写进 `web/sdk/*.test.mjs`（`node --test` 会在 CI 的 `web` job 跑）；本地只允许编辑 + `git`。
- 提交身份固定：`peerdrive <peerdrive@peerdrive.invalid>`（clone/worktree 后先 `git config user.name peerdrive && git config user.email peerdrive@peerdrive.invalid`）；不要用个人邮箱。
- 外部依赖不自己加（sdk 要求零依赖）。

## 任务（按天；D0 只读等 Integrator 骨架——现已完成）
- D1 纯 JS（零依赖 ESM，不 npm install 运行时包）
  - `web/sdk/sha256.js`：增量 SHA-256（抄 peerdrive-client 的 `src/sha256.js`，注明来源 commit）
  - `web/sdk/invite.js`：解析 `p2pdrive://<nodeID>?s=&t=&d=`
  - `web/sdk/mux.js`：9 字节帧 `[type:1][streamID:4][len:4]` 多路复用（与 `net/mux.go` 同格式）
  - `web/sdk/rpc.js`：4 方法 JSON 帧 + `blob.open` 流式读
  - `node --test`（CI 的 `web` job），用 Go 侧生成/手写的 wire fixture 做字节级对拍。
- D2
  - `web/sdk/signal.js`（WS：OPEN/OFFER/ANSWER/CANDIDATE/HEARTBEAT 子集；**我们不用 PeerJS 库**，只兼容它的信令协议）
  - `web/sdk/rtc.js`（原生 `RTCPeerConnection`；browser 是 offerer：`createDataChannel('drive', {ordered:true})` → offer → 经 WS 发 OFFER，metadata `p2pd/1;proto=classic`）
  - `web/sdk/client.js`：`connect(uri, {onProgress})` → hello(token) → `share()` / `open(path,{off})` / `save(path,{name,onProgress})` / `close()`
  - 对着本地 `p2pdrive serve`（Lane A 的 classic + Integrator 的 cmd）跑通握手。
- D3
  - `web/sdk/save.js`：`showSaveFilePicker` 流式写盘（createWritable → 分块 write + sha update + 进度 → close → sha 比对）；无 API 时 Blob 回退（校验后再下载）。
  - `web/panel/panel.html`：单文件（构建时内联 sdk），`#u=` 或粘贴 invite → 列表 → 保存 → 进度/错误态。
- D4 panel 联调 + BrowserSave 通过。
- D5 QA：浏览器端校验；`showSaveFilePicker` 不存在时回退；纯函数回归。

## 约束
- 零依赖（运行时不引第三方包）；不改 `core/`、`go.mod`；不新建顶层目录。
- 每天 09:30 rebase；18:00 push `origin 1214/web`；`STATUS.md` ≤5 行。
- wire 格式有歧义 → 提 `[api-change]` 给 Integrator（不要自己改 spec）。

## 汇报格式
分支 + commit；CI run 结论；已完成/未完成；阻塞点；`[api-change]`（如有）。