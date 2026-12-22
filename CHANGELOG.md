# Changelog

## Unreleased

### Added

- **MVP-1 节点原生分块（branch `1214-chunk`，pre-release）**：
  - `core/chunk.go`：`Chunk` / `FileManifest` / `ChunkManifestParams` / `ChunkManifestResult` / `ChunkOpenParams` / `ChunkOpenHeader`，常量 `ChunkSize=1 MiB`、`ChunkCaps="chunk.v1"`、分页默认 256 / 最大 1024；`ProtocolVersion` 保持 1。
  - `blob`：`schema.sql` 新增 `file_manifest` / `file_chunk`（`chunk_sha` 索引）；`Put/PutNamed` 改为按 1 MiB 分块写 chunk CAS + manifest（blob 行每 256 块短事务）；`PutRef` 单遍流式计算完整 sha + 块 sha 并写 manifest（零拷贝）；新增 `Manifest` / `ManifestPage` / `Segments` / `OpenChunk`；`Open/Stat/Has` 透明拼装 chunked 文件，旧整文件 blob 虚拟单 chunk；ref 外部文件缺失/变更所有入口 `NOT_FOUND`（不回退 manifest）；CAS 优先清/跳过外部引用。
  - `rpc`：可选 `ChunkStore` 接口（`ManifestPage` / `OpenChunk`）；`NewServer` 在 Store 实现它时向 `hello.caps` 追加 `chunk.v1`（旧 fakeStore caps 仍为 `["sha256","range"]`）；新增 `x.chunk.manifest`（分页、按 `(scope, fileSha)` 鉴权）与 `x.chunk.open`（header + 原始字节，禁裸 chunk_sha 查询）；`Client` 新增 `ChunkManifest` / `FetchManifest` / `OpenChunk` / `HasCap`。
  - `transfer`：新增 `ChunkSource` / `ChunkTask` / `ChunkFetcher`（默认并发 4、尝试上限 3；`.part.state` 位图续传 + 原子 rename；状态缺失/不匹配截断清空重来；`io.LimitReader(N+1)` 防超大流/OOM；错误分级重试；空文件显式 0 字节分支；整文件 sha 校验后原子改名）；旧顺序 `Manager` 不变。
  - `cmd/p2pdrive`：`serve` 的 caps 增加 `chunk.v1`；新增 `manifest <file_sha> [--json]` 与 `segments <chunk_sha>` 本地查询命令；`ingest` 默认 ref 与 `--copy` 走新分块 manifest 存储。
  - 文档：`约定.md`、`docs/spec/{data-model,wire,modules}.md`、`docs/cli.md`、`README.md`、`STATUS.md`、`docs/adr/003-mvp1-chunking.md` 补齐分块模型、协议、CLI 与边界。
- `cmd/p2pdrive` 接线：`serve` 组装 key/gate/blob/library/transfer/net/rpc/api 并启动 P2P accept 与本地 API/console；`id`、`ingest`、`token` 本地可用；`ls`、`pull` 走真实 `ParseInvite → net.Dial → rpc.Dial → share.get`，`ls --json` 输出 `{"snapshot": ...}`，`pull` 经 `transfer.Manager` 断点续传与整文件校验。
- `cmd/p2pdrive/adapters.go`：`rpcStore` / `rpcGate` / `apiLibrary` / `apiTransfer` 端口适配，`peerRegistry` + `apiPeerResolver` 让 `POST /api/transfers` 可经 active rpc.Client 拉取远端 blob。
- `blob` 外部引用：单表 `blob` 增加 `ext_path` / `ext_mtime`；新增 `Store.PutRef(filePath, name)`（流式 sha256 + 规范绝对路径登记，不复制进 `blobs/`）；`resolvePath`/`openResolved` 统一解析并校验外部文件 size/mtime，未登记/变更/缺失返回 `NOT_FOUND`；CAS 优先且保留普通 `Put` 行为。
- `cmd/p2pdrive ingest --ref`：零拷贝登记外部文件，输出追加 `mode=ref`；CLI 在哈希前校验合集名与入口路径。
- 浏览器 ↔ native classic 互通：`web/sdk` 使用 `ctl` DataChannel label 并发送 `{"type":"init","proto":"classic"}` 握手；`net` listener 接受任意 label 的首条通道。
- `docs/cli.md`：补充 `ingest` / `token` 概念说明，以及 `serve` / `id` / `ingest` / `token` / `ls` / `pull` 全部子命令与参数教程。
- Web Console 内联预览：图片 / 视频 / 文本条目支持“预览”弹层；通过 `blob.open` 流读取，完整读取时校验 sha256 后用 `Blob URL` 显示图片/视频或在 `<pre>` 显示文本；文本超过 2 MiB 仅显示前缀，图片/视频超过 128 MiB / 1 GiB 时提示下载后查看；关闭预览会取消流并 revoke Blob URL。
- Web Console 文件列表直接显示完整 `sha256`，点击 sha 文字即可复制完整值，去掉单独的“复制 sha”按钮。
- Web SDK / GitHub Pages 控制台支持 `chunk.v1`：`web/sdk/rpc.js` 新增 `chunkManifest` / `fetchChunkManifest`（分页 + 元数据/索引/总大小校验）/ `openChunk`，默认 hello caps 增加 `chunk.v1`；`Client.open(off=0)` / `save` 在节点声明 `chunk.v1` 时走 manifest + `x.chunk.open` 逐块校验 sha256（`ChunkBodyReader`），`off>0`、旧节点或 `UNSUPPORTED` 自动回退 `blob.open`；进度事件带 `mode/chunkCount/chunkSize`。Pages 控制台节点条显示 `chunk.v1` 标记、传输记录显示分块数量、预览状态标注分块读取；`web/panel/panel.html` 与 `web/console-pages/index.html` 内联 SDK 已重建。

### Changed

- `blob` 索引从单 `blob` 表升级为 `blob` + `file_manifest` + `file_chunk`（节点内部存储升级；未正式部署，不做旧库迁移）；`Put/PutRef` 默认生成 `FileManifest`，`Stat/Open/Has` 对 chunked 文件透明兼容，协议与 `ShareSnapshot` 不变。
- `p2pdrive ingest` 默认改为原地引用（`PutRef`，不复制字节、不写入 `blobs/`），输出带 `mode=ref`；新增 `--copy` 显式复制进 CAS（输出 `mode=copy`），`--ref` 保留兼容（默认 true，`--ref=false` 等价 `--copy`）。两种模式均写分块 manifest。
- 移除本地默认共享范围 `share.json`、`p2pdrive share set/show` 命令及 `GET/PUT /api/share` 接口；远端可见范围只由 token 的 `scope` 决定，避免“默认范围”与实际鉴权不一致造成误解。
- 本地 API `POST /api/ingest` 的 JSON `localPath` 模式改为 `Store.PutRef` 原地引用；原始字节流上传模式仍走 `Store.Put`（必须落盘保存字节）。
- `serve` / `token` / `id` 的 `--signal` 默认值改为公共 PeerJS `wss://0.peerjs.com`（`P2PDRIVE_SIGNAL` 可覆盖，`--signal ""` 可关闭）；`id` 新增 `--signal` 参数。
- `p2pdrive pull` 落盘路径改为保留完整条目路径 `<collection>/<entrypath>`（例如 `--out ./dl` 保存 `media/files/sample.bin` 到 `./dl/media/files/sample.bin`），与 `ls` / 网页显示一致。

### Verification

- GitHub Actions `ci` run `51123233065`（commit `8efbdaf`，branch `1214`）：`go`、`web`、`e2e` 三个 job 全绿（`go` 含新增 CLI 接线及 `cli_test.go` 用例）。
- GitHub Actions `ci` run `51126962042`（commit `01a9d9e`，branch `1214`）：`go`、`web`、`e2e` 三个 job 全绿（含外部引用 `blob`/CLI 测试）。
- 分支 CI：`1214-chunk` run `51149875179`、`1214-console` run `51149951699`、`1214-web-console` run `51140594634` 三个 job 全绿；合并后以 `1214` 最新 run 为准。

## v0.1.0-mvp0 — 2026-12-23

**1214 重构 · MVP-0 合流基线（pre-release）**

### Added

- `core` + `docs/spec/*`（architecture / wire / data-model / security / modules）：10 模块 4 层架构与线上协议 v1 冻结契约。
- `blob` + `library`：CAS（`storage/<sha[:2]>/<sha>`）+ SQLite 单表索引、合集/共享范围/ShareSnapshot、路径安全与并发锁。
- `net` + `identity`：PeerJS 兼容 WS 信令、pion/ICE、classic 9B mux、QUIC 默认承载、hy2 可选承载、直连监听、Ed25519 身份/邀请 URI/PSK/HMAC token/Gate。
- `rpc` + `transfer`：drive 协议 v1 四方法（`hello` / `share.get` / `blob.open` / `ping`），`.part` 续传、整文件 sha256 校验、原子改名、进度与取消。
- `api` + `web/console`：本地 HTTP JSON + SSE 管理面、console 四屏。
- `web/sdk` + `web/panel`：零依赖 ESM SDK（sha256 / invite / mux / rpc / signal / rtc / save / client）与单文件 `panel.html`；node 测试 80 项。
- `cmd/p2pdrive`：单二进制入口与 `serve` / `ls` / `pull` 等子命令 flag 解析骨架。
- `go.mod` / `go.sum`：Integrator 落库依赖（go 1.26.0；modernc.org/sqlite、pion ice/stun/webrtc、quic-go、hysteria core/v2、gorilla/websocket）。
- 根目录 `README.md`，补全项目介绍与文档导航。

### Fixed

- `net/peerjs.go`：信令 watchdog 改为 `context.AfterFunc`，返回前确定性撤销，修复 `dialSignaling` 误关刚建好的 WS。
- `net/net_test.go`：listener 先完成信令注册再拨号；合约测试改为 dialer 先写、流自带 1 字节编号并按 tag 认领，修复 QUIC 懒打开/Accept 顺序导致的超时与数据错配。
- `net/link.go` + `net/transport_hy2.go`：直连 hy2 改为首个通过口令校验的客户端按需建会话并启动 `Serve`，消除幽灵占位会话；补 `TestLinkDirectHy2` 回归测试。
- `web/sdk/mux.js` + `web/panel/panel.html`：修复半关闭——对端 FIN 后本端 `end()` 仍发送 CLOSE，避免双向流回程读挂起；同步重建 panel 内联 bundle。

### Verification

- GitHub Actions `ci` run `51114191798`（commit `ea1b500`，branch `1214`）：`go`、`web`、`e2e` 三个 job 全绿。
- 发布文档提交 `8d083d0` 的 CI run `51115341204`、`52f0132` 的 CI run `51115799728`：三个 job 全绿。
- PR #449–#454 均已合入 `1214`。

### Known limitations

- `cmd/p2pdrive` 的 `serve / ls / pull / ingest / share / token` 尚未完成真实模块接线（当前输出 `not wired yet`）；`scripts/e2e.sh` 三条黄金（List / Pull / BrowserSave）仍为 `PENDING` 骨架。
- `rpc.Deps` / `api.Deps` 的端口类型适配器仍待对齐；实网 NAT/TURN 端到端联调与性能冒烟未跑。
- 本版本为 MVP-0 合流基线 pre-release，不建议作为最终用户可用版本分发。