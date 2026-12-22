# STATUS · 1214

> 最后按当前代码与 CI 配置核对：2026-12-23。这里只写已落地的事实与明确缺口。

## 已实现

- **CLI（`cmd/p2pdrive`）**：`serve / id / ingest / token / manifest / segments / ls / pull` 全部接线，参数以 [docs/cli.md](docs/cli.md) 为准。
- **本地管理面（`api` + `web/console`）**：与本地 API 共用 `--api`（默认 `127.0.0.1:7460`）；四屏管理台、`#token=` / cookie 登录、非回环监听强制 `--admin-token`、集合条目下载与传输结果下载（attachment、`HEAD`、单段 `Range`）。
- **存储（`blob` + `library`）**：SQLite `blob` / `file_manifest` / `file_chunk`；`ingest` 默认 `ref` 原地引用（零拷贝，核验源文件 size/mtime），`--copy` 按 1 MiB 分块写 chunk CAS；未登记或源文件变化返回 `NOT_FOUND`；CAS 优先于外部引用。
- **协议（`rpc`）**：核心 4 方法 `hello / share.get / blob.open / ping`（v1 不变）+ `hello.caps: "chunk.v1"` + `x.chunk.manifest`（分页 256/最大 1024）+ `x.chunk.open`（按 `(fileSha, idx)` 鉴权）。`blob.open` 对 chunked 文件透明拼装。
- **传输（`transfer`）**：
  - 顺序 `Source` 路径：`.part` 续传 + 整文件 SHA-256 + 原子 rename。
  - `ChunkFetcher`：默认并发 4、每块最多 3 次尝试；`.part.state` 位图续传（原子 rename）；`LimitReader(N+1)` 防超大流；按错误类型重试；全部完成后整文件校验再 rename；空文件显式 0 字节分支。
  - 分块接入：调用方只在对端 `HasCap("chunk.v1")` 时提供分块 `ChunkProvider`（CLI `pull` 在 `remote.go` 判断，管理台由 `peerRegistry.FetchManifest` 先检查）；`Manager.tryChunkSave` 在 `FetchManifest` 成功且与 entry 的 sha/size 匹配时走分块下载，取不到 manifest 或元数据不匹配回退 `saveOne`（分块 `Fetch` 开始后失败则任务直接 failed）。
- **Web（`web/`）**：零依赖 ESM SDK（WebRTC DataChannel + 9 字节 mux + 4 方法 + `x.chunk.*`）；`panel.html` 单文件；`console/` 本地管理台（构建进二进制）；`console-pages/` Pages 控制台（与 `1214` 同分支，支持同页面断线重连续传 P1a 与刷新续传 P1b：OPFS `.part` + IndexedDB 元数据，完成后 `exportPending` 导出）。
- **网络（`net`）**：PeerJS 兼容 WS 信令、pion ICE + WebRTC、`quic`（默认）/ `hy2`（需 `--bandwidth`）/ `classic` 承载；默认公共 PeerJS 信令，可 `--signal` 替换/置空。ICE 仅配置 STUN（内置公共 STUN 列表，可用 `--stun` 覆盖），**无 TURN 中转**。
- **身份（`identity`）**：Ed25519 节点密钥（`node.key`）、`nodeID` 指纹、PSK OFFER 校验、HMAC share token（`scope` + `exp`）、invite URI 编解码。

## 验证

- CI 工作流 `.github/workflows/ci.yml`：`go`（`go mod tidy` 检查 / gofmt / build / vet / test / `scripts/check-deps.sh`）、`web`（`node --test web/sdk`）、`e2e`（`bash scripts/e2e.sh` + `bash scripts/smoke-perf.sh`）。
- `scripts/e2e.sh` 三条黄金：List（真实 `ls --json` 校验 sha/size）、Pull（2.5 MiB 分块 + `.part.state` 位图续传 + 整文件 sha）、BrowserSave（headless Chrome + 真实 `web/sdk` + 独立 sha 校验）。均在本地回环/本地信令下运行。
- `scripts/smoke-perf.sh`：32 MiB 随机文件 `ingest --copy` + 回环 QUIC `pull`，输出耗时与吞吐（无硬阈值）。
- Pages 控制台（`1214`）：`Deploy web console to Pages` 工作流在 `1214` push 时构建 `web/console-pages/index.html` 并推送到 `gh-pages` 分支，线上 <https://hana-ame.github.io/peerdrive/>。

## 待办 / 已知缺口

- 真实公网 NAT 穿透端到端联调未做；当前仅 STUN，无 TURN 中转兜底。
- Pages 刷新续传（P1b）只实现路线 A（OPFS `.part` + IndexedDB 元数据，占双份磁盘）；Safari/Firefox/手机端若没有 OPFS 同步句柄或 `showSaveFilePicker`，回退为直接保存（Blob 回退大文件仍有 OOM 风险）；路线 B（保存 `FileSystemFileHandle`）未做。
- token 不支持单个 token 吊销（换 token 只能换 scope/过期时间；无按 token ID 黑名单）。
- 未正式部署：schema 直接为最新版本，不做旧库迁移。

## 不做

分享站 / seed / cache / 搜索 / 审核 / 激励 / 多源调度器本身（未来另起 repo）；服务端转码、账号体系、按人权限。