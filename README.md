# peerdrive · 1214

私有 P2P 网盘：**分享（share）→ 浏览（browse）→ 校验保存（save）**。

一个节点把本地文件发布成共享清单（Collection + ShareSnapshot），另一端的节点或浏览器通过邀请 URI 直连上来浏览、校验并保存文件；零账号、零中心存储、零重框架。

> 本仓库当前版本是 `1214` orphan 分支上的从零重写（`v0.1.0-mvp0` 为 MVP-0 合流基线预览）。旧 `main` 及其历史只作素材参考，不参与本次代码基线。

## 架构：10 个模块、4 层，依赖只向下

```
L3 入口   cmd/p2pdrive（单二进制）  api（本地 HTTP+SSE）  web（sdk / panel / console）
L2 业务   rpc（drive 协议）  library（合集+共享）  transfer（取数/保存）
L1 适配   blob（CAS+SQLite）  net（信令+打洞+多路流）  identity（Ed25519+token+准入）
L0 内核   core（类型+线上契约+错误码，仅 stdlib）
```

核心边界：

- **共享面唯一**：对外只暴露带版本的 `ShareSnapshot`，不暴露本地全量索引。
- **存储**：chunk CAS 路径 `storage/<sha[:2]>/<sha>`，SQLite `blob` + `file_manifest` + `file_chunk`（MVP-1 分块）；外部 ref 零拷贝，未登记/变更 → 404。
- **线上协议 v1**：一条流一个请求，固定 4 核心方法 `hello / share.get / blob.open / ping`；只加不破；MVP-1 通过 `hello.caps: "chunk.v1"` + additive `x.chunk.manifest / x.chunk.open` 暴露分块，协议仍为 v1。
- **传输**：`quic`（默认）/ `hy2`（弱网显式启用）/ `classic` 回退；浏览器走 WebRTC DataChannel + 9 字节帧复用。
- **身份与准入**：Ed25519 nodeID + PSK `secret`（OFFER 先验）+ HMAC `share token`；默认只监听 `127.0.0.1`。

## 模块一览

| 模块 | 层 | 职责 |
|---|---|---|
| `core` | L0 | 类型、线上帧、错误码（只 import stdlib） |
| `blob` | L1 | 内容寻址存储 + SQLite 索引（`blob` / `file_manifest` / `file_chunk`，分块与外部引用） |
| `net` | L1 | PeerJS 兼容 WS 信令、pion/ICE、QUIC/hy2/classic 会话与多路流 |
| `identity` | L1 | Ed25519 身份、invite、PSK、HMAC share token、Gate |
| `library` | L2 | 合集增删改、共享范围 → ShareSnapshot、路径安全 |
| `transfer` | L2 | `.part` 续传、整文件 sha256 校验、原子改名、进度/取消；`ChunkFetcher` 并发分块 + `.part.state` 位图续传 |
| `rpc` | L2 | drive 协议 v1 服务端/客户端（核心 4 方法 + `x.chunk.*` 扩展） |
| `api` | L3 | 本地 HTTP JSON + SSE 管理面，托管 `/` 管理台静态页面 |
| `web` | L3 | 零依赖 ESM SDK、单文件 `panel.html`、四屏管理台 `console` |
| `cmd/p2pdrive` | L3 | 单二进制入口：`serve / id / ingest / token / manifest / segments / ls / pull` 已接线 |

## 管理台（Web 管理薄层）

`p2pdrive serve --api 127.0.0.1:7460` 在同一个监听地址同时提供管理台和本地 API：`/` 是管理台、`/api/*` 是 API。设置 `--admin-token` 后支持页面登录框和 `/#token=<admin-token>` fragment 登录。详见 [管理台文档](docs/web-console.md)、[CLI 用法与参数教程](docs/cli.md)、[api 模块说明](api/README.md)。

## 目录

```
core/ blob/ net/ identity/ library/ transfer/ rpc/ api/
web/{sdk,panel,console}/  cmd/p2pdrive/
docs/spec/{architecture,wire,data-model,security,modules}.md
docs/{cli,comparison,web-console}.md
docs/adr/{001-ci-only-build,002-dependency-strategy,003-mvp1-chunking}.md
scripts/{check-deps.sh,e2e.sh}  .github/workflows/ci.yml
约定.md  时间表.md  STATUS.md  CHANGELOG.md
```

## 文档入口

- [约定.md](约定.md)：项目宪法（MVP-0 范围、冻结契约、纪律）
- [docs/spec/architecture.md](docs/spec/architecture.md)：一页架构速览
- [docs/spec/modules.md](docs/spec/modules.md)：模块签名与文件清单
- [docs/spec/wire.md](docs/spec/wire.md)：线上协议 v1
- [docs/spec/data-model.md](docs/spec/data-model.md)：数据模型
- [docs/spec/security.md](docs/spec/security.md)：安全模型与硬测试
- [docs/web-console.md](docs/web-console.md)：管理台（`/` 页面、`/api` 同监听、`#token` 登录与路由对照）
- [docs/cli.md](docs/cli.md)：CLI 概念（ingest / token）与全部子命令、参数教程
- [docs/comparison.md](docs/comparison.md)：与 croc、magic-wormhole、FilePizza、LocalSend 等同类工具的对比矩阵
- [CHANGELOG.md](CHANGELOG.md)：版本与发布说明

## 当前状态（v0.1.0-mvp0）

- 10 个模块的代码与单元测试已合流入 `1214`；`go`（deps / gofmt / build / vet / test / check-deps）、`web`（node 测试）、`e2e` 三个 CI job 全绿。
- `cmd/p2pdrive` 已接线：`serve` 组装 identity/blob/library/transfer/net/rpc/api 并启动本地管理面（[管理台](docs/web-console.md) + API）与 P2P accept 循环；`id / ingest / token` 本地可用；`ls / pull` 走真实 invite → net.Dial → rpc；浏览器 classic 与 native 的 DataChannel 握手已对齐（label `ctl` + JSON init）。
- `blob` 支持外部引用：`p2pdrive ingest <file> --collection NAME [--path PATH]` 默认零拷贝登记外部文件（只记绝对路径 + size/mtime，不复制进 `blobs/`）；只有写入 `blob.db` 的引用可读，源文件缺失、被修改或未登记一律 `NOT_FOUND`（404）；需要独立副本时显式加 `--copy`，CAS 优先。
- **MVP-1 分块（已合入 `1214`）**：每次 ingest 生成 `FileManifest`（固定 1 MiB 分块；ref 零拷贝同时算块哈希，`--copy` 分块写 CAS）；`blob.open` 透明兼容旧客户端；`hello.caps` 声明 `chunk.v1`，新增 `x.chunk.manifest` / `x.chunk.open`（按 `(scope, fileSha)` 鉴权）；新增 `p2pdrive manifest` / `p2pdrive segments` 与 `transfer.ChunkFetcher`（`.part.state` 位图续传、LimitReader 防超大流、错误分级重试）。`p2pdrive pull` 与本地管理台传输在对方声明 `chunk.v1` 时优先走 `ChunkFetcher` 并发分块下载，旧节点/无 manifest 自动回退 `blob.open` 顺序续传；Web SDK 在节点声明 `chunk.v1` 时通过 manifest + `x.chunk.open` 分块下载/预览并逐块校验 sha256（旧节点自动回退 `blob.open`），Pages 控制台支持同页面断线自动重连续传。不含分享站/seed/cache/搜索/审核/激励；多源调度留给未来独立 repo。详见 `docs/adr/003-mvp1-chunking.md`。
- **e2e 三条黄金已换真断言**：`scripts/e2e.sh` 在 CI 中真实启动 `p2pdrive serve`，验证 List（真实 `ls --json` snapshot sha/size）、Pull（2.5 MiB 三块分块下载 + `.part.state` 位图续传 + 整文件 sha）、BrowserSave（真实 headless Chrome + `web/sdk` 保存并独立校验 sha）；另有性能冒烟脚本 `scripts/smoke-perf.sh`（CI 运行并输出吞吐读数，无硬性阈值）。
- 仍处于 **MVP-0 预览**：实网 NAT 穿透联调未跑（当前 ICE 只配置 STUN，无 TURN 中转兜底；需要真实公网环境）。详见 `STATUS.md` 与 `CHANGELOG.md`。
- 开发期约束：本地不 `go build` / `go test` / `go vet` / `node --test`，全部编译、测试、静态检查走 GitHub Actions（`.github/workflows/ci.yml`）。

## 邀请 URI（冻结）

```
p2pdrive://<nodeID>?s=<signal>&t=<token>&d=<host:port>
```

`nodeID` 固定 Ed25519 公钥指纹；`s` 为信令地址，`t` 为只读 share token，`d` 为可选直连地址。三档可见性：`public` / `unlisted` / `private`。

## License

MIT © 2026 Hana-ame（见 [LICENSE](LICENSE)）