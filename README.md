# peerdrive · 1214

私有 P2P 网盘：**分享（share）→ 浏览（browse）→ 校验保存（save）**。

节点把本地文件登记进合集（Collection），生成带版本号的 `ShareSnapshot`；另一端的 CLI 或浏览器拿着 `p2pdrive://` 邀请 URI 直连上来，只读浏览、按 range/分块读取、校验 SHA-256 后保存。零账号、零中心存储。

> 集成分支：`1214`。项目当前为开发预览，节点服务尚未正式部署。

## 架构

10 个模块、4 层，import 只向下（CI 由 `scripts/check-deps.sh` 检查）：

```
L3 入口   cmd/p2pdrive（单二进制）  api（本地 HTTP+SSE+管理台）  web（sdk / panel / console）
L2 业务   rpc（drive 协议）  library（合集+共享快照）  transfer（取数/保存/分块下载）
L1 适配   blob（CAS+分块索引+外部引用）  net（信令+打洞+多路流）  identity（Ed25519+token+准入）
L0 内核   core（类型+线上契约+错误码，仅 stdlib）
```

核心边界：

- **共享面唯一**：对外只暴露带版本的 `ShareSnapshot`，不暴露本地全量索引。
- **存储**：`blobs/<sha[:2]>/<sha>` CAS + SQLite `blob` / `file_manifest` / `file_chunk`。`ingest` 默认原地引用（零拷贝，只登记路径 + size/mtime + 1 MiB 分块 manifest），未登记或源文件变化一律 `NOT_FOUND`（404）；`--copy` 才把字节按块复制进 CAS。
- **线上协议 v1**：一条流一个请求，核心 4 方法 `hello / share.get / blob.open / ping` 冻结；分块通过 `hello.caps: "chunk.v1"` + additive `x.chunk.manifest / x.chunk.open` 暴露，`blob.open` 对旧客户端透明拼装；`share.get` 支持可选游标分页（`hello.caps: "share.page.v1"`，默认 512 / 最大 2000 条），旧客户端零参数仍拿整份快照。
- **传输**：`quic`（CLI 默认）/ `hy2`（显式 `--bandwidth`）/ `classic`（浏览器 WebRTC DataChannel，9 字节帧复用）。invite 的 `p=` 会写进节点协议，CLI 拨号自动按它选协议（旧 invite 无 `p=` 时先 quic 再 classic 回退）。ICE 目前只配置 STUN，**没有 TURN 中转支持**。
- **身份与准入**：Ed25519 `nodeID` 绑定到传输层（quic/hy2 服务端证书由节点密钥签、客户端校验证书公钥 === nodeID；classic 用 ctl init 的 Ed25519 DTLS 指纹签名）+ 可选 PSK `secret` + 自包含 HMAC `share token`（v2：派生 HMAC 子密钥、TTL 必填、可单 token 吊销）。本地管理 API 默认监听 `127.0.0.1:7460`，非回环监听必须设置 `--admin-token`；`POST /api/share/token` 的 `scope` 必填、`ttlSec` 必须 1 秒..10 年。P2P 直连 UDP 默认 `--listen :0`。

## 快速开始

```bash
# 构建
go build -o p2pdrive ./cmd/p2pdrive

# 节点 A：登记文件（默认原地引用）并签发 scope=media 的邀请（p=quic 告诉对端用 quic 拨号）
p2pdrive ingest ./movie.mkv --storage ./nodeA --collection media --path movies/movie.mkv
p2pdrive serve --storage ./nodeA --proto quic
INVITE="$(p2pdrive token --storage ./nodeA --scope media --ttl 24h --proto quic | sed -n 's/^invite: //p')"

# 节点 B：查看清单并拉取（按 invite 的 p= 自动选协议；也可 --proto 显式指定）
p2pdrive ls "$INVITE"
p2pdrive pull "$INVITE" media/movies/movie.mkv --out ./download
```

浏览器只能走 `classic`：给浏览器供文件的节点用 `p2pdrive serve --proto classic`（管理台签发的 invite 会自动带 `p=classic`）。本地管理台与 API 共用 `--api` 地址，启动后打开 <http://127.0.0.1:7460/>。

## CLI 子命令

| 命令 | 作用 |
|---|---|
| `serve` | 启动节点：本地 API + 管理台 + P2P RPC 服务 + 网络监听 |
| `id` | 打印 `nodeID` 与不带 token 的邀请 URI |
| `ingest` | 把本地文件登记进合集；默认 `ref` 零拷贝，`--copy` 分块写入 CAS |
| `token` | 签发带 scope / TTL 的 share token 和邀请 URI |
| `ls` | 连接远端并打印 `ShareSnapshot`（`--json` 输出 JSON） |
| `pull` | 从远端拉取一个条目，支持断点续传与整文件 SHA-256 校验 |
| `manifest` | 查看本地 `file_manifest` / `file_chunk` 分块清单 |
| `segments` | 按 `chunk_sha` 查询本地哪些文件片段包含该块 |

完整参数、默认值、环境变量和输出示例见 [docs/cli.md](docs/cli.md)。

## 当前状态

- **已实现**：10 个模块 + CLI 全部接线；本地管理台（四屏、登录、浏览器下载/Range）；外部引用与分块 manifest；CLI `pull` 与本地管理台传输在远端声明 `chunk.v1` 时走 `ChunkFetcher` 并发分块下载（`.part.state` 位图续传、LimitReader 防 OOM、整文件校验），取不到 manifest 或元数据不匹配时回退 `blob.open` 顺序续传；Web SDK 支持 `chunk.v1` 分块预览/保存与旧节点回退、`share.page.v1` 自动翻页合并；CLI `ls`/`pull` 与管理台出站拉取支持 `--secret`；浏览器端（SDK / `panel.html`）支持同页面断线重连续传（P1a）与刷新/重开页面后续传（P1b，OPFS `.part` + IndexedDB 元数据，路线 A）。
- **验证**：GitHub Actions `go` / `web` / `e2e` 三个 job。`scripts/e2e.sh` 覆盖三条黄金链路（List / Pull / BrowserSave）；`scripts/smoke-perf.sh` 做本地回环吞吐冒烟（每次运行输出读数，不设硬阈值）。
- **已知限制**：真实公网 NAT 穿透端到端联调未跑（仅 STUN，无 TURN 中转）；本地开发与验证遵循 CI-only，不在本地跑 Go/Node 测试；浏览器刷新续传依赖 OPFS + IndexedDB（路线 A，暂存与导出目标会临时占双份磁盘），不支持 OPFS 同步句柄或没有 `showSaveFilePicker` 的浏览器/手机端回退直接 Blob 保存，大文件仍有 OOM 风险；classic 传输下浏览器没有节点密钥，不参与 nodeID 指纹绑定。
- **明确不做**：分享站 / seed / cache / 搜索 / 审核 / 激励 / 多源调度器本身（未来另起 repo）；不做服务端转码 / 预览、账号体系、按人吊销。

详见 [STATUS.md](STATUS.md) 与 [CHANGELOG.md](CHANGELOG.md)。

## 邀请 URI

```
p2pdrive://<nodeID>?s=<signal>&t=<token>&d=<host:port>&p=<quic|hy2|classic>
```

- `nodeID`：Ed25519 公钥 SHA-256 指纹的前 32 位 hex（pin 在 URI 里）。
- `s`：PeerJS 兼容信令地址，可省；CLI 默认 `wss://0.peerjs.com`。
- `t`：只读 share token，可省（无 token 的会话需要 PSK 或节点开放策略，当前 CLI 的 `Policy.Open` 恒为 false）。
- `d`：可选直连 UDP 地址（可重复）。
- `p`：可选，节点监听的传输协议；拨号端优先按它选协议（没有则 `quic → classic` 回退）。
- 可见范围只由 token 里的 `scope` 决定：`all`、`<collection>` 或 `<collection>/<prefix>`；没有单独的默认共享配置或可见性档位。

## 文档

- [约定.md](约定.md)：项目范围与冻结契约
- [STATUS.md](STATUS.md)：当前实现状态、验证与待办
- [CHANGELOG.md](CHANGELOG.md)：本轮改动与验证
- [docs/cli.md](docs/cli.md)：CLI 用法与参数教程
- [docs/web-console.md](docs/web-console.md)：本地管理台
- [docs/spec/architecture.md](docs/spec/architecture.md)：架构与请求路径
- [docs/spec/wire.md](docs/spec/wire.md)：线上协议 v1 + `x.chunk.*`
- [docs/spec/data-model.md](docs/spec/data-model.md)：类型、SQLite schema、外部引用与续传状态
- [docs/spec/security.md](docs/spec/security.md)：身份、鉴权、监听边界与安全约束
- [docs/spec/modules.md](docs/spec/modules.md)：10 个模块的职责、接口与测试
- [docs/comparison.md](docs/comparison.md)：与同类工具的对比
- [docs/adr/](docs/adr/)：关键决策记录

## License

MIT © 2026 Hana-ame（见 [LICENSE](LICENSE)）