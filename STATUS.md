# STATUS · 1214

> 最后按当前代码与 CI 配置核对：2026-12-25。这里只写已落地的事实与明确缺口。

## 已实现

- **CLI（`cmd/p2pdrive`）**：`serve / id / ingest / token / manifest / segments / ls / pull` 全部接线，参数以 [docs/cli.md](docs/cli.md) 为准。`token`/`id` 的 `--proto` 写入 invite `p=`；`ls`/`pull` 按「显式 `--proto` > invite `p=` > `quic → classic` 回退」选协议，拨号端用一次性 Ed25519 临时身份（`identity.NewEphemeralKey`）。
- **本地管理面（`api` + `web/console`）**：与本地 API 共用 `--api`（默认 `127.0.0.1:7460`）；四屏管理台、`#token=` / cookie 登录、非回环监听强制 `--admin-token`、集合条目下载与传输结果下载（attachment、`HEAD`、单段 `Range`）。`POST /api/share/token` 强制显式 `scope`（经 `library.ValidScope` 校验）与有限 `ttlSec`（1 秒..10 年）；`POST /api/share/token/revoke` 吊销单个 token。
- **存储（`blob` + `library`）**：SQLite `blob` / `file_manifest` / `file_chunk`；`ingest` 默认 `ref` 原地引用（零拷贝，核验源文件 size/mtime），`--copy` 按 1 MiB 分块写 chunk CAS；未登记或源文件变化返回 `NOT_FOUND`；CAS 优先于外部引用。`Library.Allows` 返回 `(bool, error)`（不在 scope / 配置错误分开），结果按 scope + 合集文件指纹缓存（上限 128 条，合集变化自动失效）。
- **协议（`rpc`）**：核心 4 方法 `hello / share.get / blob.open / ping`（v1 不变）+ `hello.caps: "chunk.v1"` + `x.chunk.manifest`（分页 256/最大 1024）+ `x.chunk.open`（按 `(fileSha, idx)` 鉴权）+ `hello.caps: "share.page.v1"`（`share.get` 可选 `after/limit` 游标分页，默认 512 / 最大 2000，回包 `next`；零参数仍是整份快照）。`blob.open` 对 chunked 文件透明拼装。默认 caps `["sha256","range","share.page.v1"]`，有 `ChunkStore` 时 `["sha256","range","chunk.v1","share.page.v1"]`。
- **传输（`transfer`）**：
  - 顺序 `Source` 路径：`.part` 续传 + 整文件 SHA-256 + 原子 rename。
  - `ChunkFetcher`：默认并发 4、每块最多 3 次尝试；`.part.state` 位图续传（原子 rename）；`LimitReader(N+1)` 防超大流；按错误类型重试；全部完成后整文件校验再 rename；空文件显式 0 字节分支。
  - 分块接入：调用方只在对端 `HasCap("chunk.v1")` 时提供分块 `ChunkProvider`（CLI `pull` 在 `remote.go` 判断，管理台由 `peerRegistry.FetchManifest` 先检查）；`Manager.tryChunkSave` 在 `FetchManifest` 成功且与 entry 的 sha/size 匹配时走分块下载，取不到 manifest 或元数据不匹配回退 `saveOne`（分块 `Fetch` 开始后失败则任务直接 failed）。
- **Web（`web/`）**：零依赖 ESM SDK（WebRTC DataChannel + 9 字节 mux + 4 方法 + `x.chunk.*` + `share.get` 分页）；`panel.html` 单文件；`console/` 本地管理台（构建进二进制）；SDK 支持同页面断线重连续传 P1a 与刷新续传 P1b（OPFS `.part` + IndexedDB 元数据，完成后 `exportPending` 导出）。
- **网络（`net`）**：PeerJS 兼容 WS 信令、pion ICE + WebRTC、`quic`（默认）/ `hy2`（需 `--bandwidth`）/ `classic` 承载；默认公共 PeerJS 信令，可 `--signal` 替换/置空。节点身份绑定到传输层：quic/hy2 服务端证书由节点 Ed25519 密钥签（`identity.Key.TLSCertificate()`），客户端由证书公钥重算 nodeID 校验；classic 的 ctl init 带 `{id, pk, fp, sig}`（对 `"p2pdrive/dtls/v1|<nodeID>|<fp>"` 的 Ed25519 签名），对端校验签名、nodeID 与实测 DTLS 证书指纹（浏览器无节点密钥可省略该组字段）。ICE 仅配置 STUN（内置公共 STUN 列表，可用 `--stun` 覆盖），**无 TURN 中转**。
- **身份（`identity`）**：Ed25519 节点密钥（`node.key`）、`nodeID` 指纹、`TLSCertificate()`、`NewEphemeralKey()`；PSK OFFER 校验；share token v2（HMAC 子密钥 `HMAC-SHA256(seed, "p2pdrive/token-key/v2")` 与签名密钥分离，`scope` + 必填 TTL，v1 只读兼容）；单 token 吊销（`TokenID = hex(sha256(token))[:32]`，`serve` 持久化到 `<storage>/revoked-tokens.txt`）；invite URI 编解码含 `p=`。

## 验证

- CI 工作流 `.github/workflows/ci.yml`：`go`（`go mod tidy` 检查 / gofmt / build / vet / test / `scripts/check-deps.sh`）、`web`（`node --test web/sdk`）、`e2e`（`bash scripts/e2e.sh` + `bash scripts/smoke-perf.sh`）。
- `scripts/e2e.sh` 三条黄金：List（真实 `ls --json` 校验 sha/size）、Pull（2.5 MiB 分块 + `.part.state` 位图续传 + 整文件 sha）、BrowserSave（headless Chrome + 真实 `web/sdk` + 独立 sha 校验）。均在本地回环/本地信令下运行。
- `scripts/smoke-perf.sh`：32 MiB 随机文件 `ingest --copy` + 回环 QUIC `pull`，输出耗时与吞吐（无硬阈值）。

## 待办 / 已知缺口

- 真实公网 NAT 穿透端到端联调未做；当前仅 STUN，无 TURN 中转兜底。
- 网页端刷新续传（P1b）只实现路线 A（OPFS `.part` + IndexedDB 元数据，占双份磁盘）；Safari/Firefox/手机端若没有 OPFS 同步句柄或 `showSaveFilePicker`，回退为直接保存（Blob 回退大文件仍有 OOM 风险）；路线 B（保存 `FileSystemFileHandle`）未做。
- 节点一次只监听一种 `--proto`；`share.get` 分页解决单帧 1 MiB 上限，网页端列表一次性渲染全部 DOM，超大合集（万级条目）的虚拟滚动未做。
- 插件/浏览器端（classic）没有节点密钥，ctl init 不带 DTLS 指纹签名，因此浏览器到节点的 classic 会话没有 nodeID 绑定。
- 吊销集是节点本地 `revoked-tokens.txt`，不在节点间同步。
- 未正式部署：schema 直接为最新版本，不做旧库迁移。

## 不做

分享站 / seed / cache / 搜索 / 审核 / 激励 / 多源调度器本身（未来另起 repo）；服务端转码、账号体系、按人权限。