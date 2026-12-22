# Changelog

## Unreleased · 2026-12-23

### Added

- **MVP-1 节点原生分块（协议仍为 v1）**：
  - `core`：`FileManifest` / `Chunk` / `x.chunk.*` 参数与回包、`ChunkCaps = "chunk.v1"`、固定 `ChunkSize = 1 MiB`、manifest 分页默认 256 / 最大 1024。
  - `blob`：SQLite 新增 `file_manifest` / `file_chunk`（`chunk_sha` 索引）；`Put` / `PutNamed` 按 1 MiB 写 chunk CAS + manifest（chunk 行每 256 块短事务）；`PutRef` 单遍同时算整文件 sha 与块 sha，零拷贝登记外部路径；新增 `Manifest` / `ManifestPage` / `Segments` / `OpenChunk`；`Open` / `Stat` / `Has` 透明拼装 chunked 文件，旧整文件虚拟为单 chunk；外部引用缺失/变化返回 `NOT_FOUND`。
  - `rpc`：可选 `ChunkStore`（`ManifestPage` / `OpenChunk`），支持时 `hello.caps` 追加 `chunk.v1`；新增 `x.chunk.manifest` 与 `x.chunk.open`（均先按 `(scope, fileSha)` 鉴权，无裸 `chunk_sha` 入口）；客户端新增 `ChunkManifest` / `FetchManifest` / `OpenChunk` / `HasCap`。
  - `transfer`：新增 `ChunkSource` / `ChunkProvider` / `ChunkFetcher`（并发 4、最多 3 次尝试、`.part.state` 位图续传、`LimitReader`、错误分级、整文件校验、空文件分支）；`Manager` 新增 `tryChunkSave`，取不到 manifest/元数据不匹配或旧对端时回退 `blob.open` 顺序续传。
  - `cmd/p2pdrive`：`serve` 声明 `chunk.v1`；新增 `manifest` / `segments`；`pull` 与管理台传输接入 `ChunkFetcher`。
  - `web/sdk`：支持 `chunk.v1` 分块预览/保存、逐块 sha 校验，旧节点或 `off>0` 回退 `blob.open`；`panel.html` 同步重建。
- **e2e 真断言与性能冒烟**：`scripts/e2e.sh` 覆盖 List / Pull / BrowserSave 并做真实断言（含 2.5 MiB 分块 pull 续传、headless Chrome 保存与独立 sha 校验）；`scripts/smoke-perf.sh` 跑 32 MiB 回环 QUIC pull 输出吞吐；均已加入 CI。
- **本地管理台增强**：管理台静态资源 `go:embed` 进二进制（`web/console/embed.go` → `api.Deps.ConsoleFS`）；`/api/collections/{name}/download` 与 `/api/transfers/{id}/download` 支持 attachment、`HEAD`、单段 `Range`；管理台显示完整 sha 并支持一键复制；支持 `/#token=` 登录与 cookie 会话。
- **Pages 控制台 P1a + P1b 合入 `1214`**：`web/sdk` 增加 `Client.reconnect()` / 断线自动重连续传 / `ERR_ENTRY_CHANGED`；P1b 新增 `resume.js`（路线 A：Worker OPFS 同步句柄写 `.part` + IndexedDB 元数据，`save({resume:true})` 每个块/片段 checkpoint，整文件 sha256 校验后 `exportPending()` 通过 `showSaveFilePicker` 或 Blob 回退导出，刷新/重开页面后 `listPending()` 续传或保存），Pages 控制台新增待续传/待保存/保存中 UI 与“删除暂存”；`1214-web-console` 分支合并后删除。
- **CLI `--secret` 支持**：`ls` / `pull` 增加 `--secret`（默认 `$P2PDRIVE_SECRET`），`dialInvite` 与本地管理台 `apiPeerResolver` 出站连接把节点 secret 传入 `net.Config.Secret`，可连接启用 PSK 的 `quic` / `hy2` 节点。

### Changed

- `p2pdrive ingest` 默认原地引用（`PutRef`，不复制字节，输出 `mode=ref`）；显式 `--copy`（或 `--ref=false`）按 1 MiB 分块写入 CAS（输出 `mode=copy`）。两种模式都生成分块 manifest。
- `blob` 索引从单 `blob` 表升级为 `blob` + `file_manifest` + `file_chunk`；未正式部署，schema 直接最新，不做旧库迁移。
- `serve` / `token` / `id` 的 `--signal` 默认改为公共 PeerJS `wss://0.peerjs.com`，`P2PDRIVE_SIGNAL` 可覆盖，`--signal ""` 关闭信令；`id` 新增 `--signal`。
- `p2pdrive pull` 落盘保留完整 `<collection>/<entrypath>`（例如 `--out ./dl` 保存为 `./dl/media/movies/movie.mkv`）。
- 移除了早期本地默认共享范围 `share.json` 与 `share set/show`：远端可见范围只由 token 的 `scope` 决定。
- 网页控制台改为 `1214` 分支维护源码（`web/console-pages/`），`.github/workflows/pages.yml` 在 `1214` push 时构建并推送 `gh-pages` 分支；不再维护独立 `1214-web-console` 分支。

### 说明

- 协议版本仍为 `1`；核心 4 方法 `hello / share.get / blob.open / ping` 与 `ShareSnapshot` 结构未改。
- ICE 目前只配置 STUN，无 TURN 中转支持；真实公网 NAT 穿透尚未联调。
- 文档已按当前代码统一重写：`README.md`、`STATUS.md`、`约定.md`、`docs/`、模块 README 与 ADR。