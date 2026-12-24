# 模块设计（1214）

> 按当前 `1214` 代码校准（2026-12-23）。冻结契约见 `约定.md` §3–§7；实现细节以代码为准，本页只列模块职责、公开接口、关键行为与测试。

## 0. 总览

```
L3 入口     cmd/p2pdrive   api   web
L2 业务     rpc   library   transfer
L1 适配     blob   net   identity
L0 内核     core
```

- 依赖只向下；同层通过消费方接口（如 `rpc.Store`、`transfer.Source`）。`scripts/check-deps.sh` 在 CI 检查。
- 一个进程内：`cmd/p2pdrive` 组装 `key/gate/blob/library/transfer/net/rpc/api`，管理台通过 `api.Deps.ConsoleFS` 内嵌提供。
- 通用约定：构造函数注入；无包级可变全局；错误用 `core.E(code, msg, ...)` / `core.Error`；退出码 `0/1/2` = 成功/运行错/用法错。

## 1. `core`（L0）

- 文件：`types.go`、`chunk.go`、`sharepage.go`（`PaginateShareSnapshot`）、`wire.go`（`WriteMsg`/`ReadMsg`）、`hash.go`、`errors.go`。
- 类型：`Hash`、`Entry`、`Collection`、`ShareSnapshot`、`NodeInfo`、`Chunk`、`FileManifest`、`ChunkManifestParams/Result`、`ChunkOpenParams/Header`、`ShareGetParams{After, Limit}`、`ShareGetResult{Snapshot, Next}`。
- 常量：`ProtocolVersion = 1`、`MaxMsg = 1<<20`、`ChunkSize = 1 MiB`、`ChunkCaps = "chunk.v1"`、`ChunkManifestPageDefault = 256`、`ChunkManifestPageMax = 1024`、`SharePageCaps = "share.page.v1"`、`SharePageDefault = 512`、`SharePageMax = 2000`。
- 错误码：`BAD_REQUEST`、`UNAUTHORIZED`、`NOT_FOUND`、`RANGE`、`UNSUPPORTED`、`INTERNAL`；`ValidHash` 校验 64 位小写 hex。
- 只 import 标准库。

## 2. `blob`（L1）

- 文件：`api.go`（facade）、`store.go`、`index_sql.go`、`schema.sql`、`*_test.go`。
- 公开 API：
  - `Open(root) (*Store, error)`、`Close() error`
  - `Put(r)` / `PutNamed(r, name)`：按 1 MiB 分块写 chunk CAS + manifest，返回文件 sha 和 size
  - `PutRef(filePath, name)`：单遍计算整文件 sha 与分块 sha，登记外部引用路径 + size/mtime + manifest，不复制字节
  - `Open(sha, off, n)`：range 读取，透明支持整文件 chunked 拼装；`n<=0` 到末尾
  - `Stat(sha)` / `Has(sha)`：chunked 从 manifest 取元数据；外部引用校验 size/mtime
  - `Manifest(fileSha)` / `ManifestPage(fileSha, after, limit)`：完整/分页 manifest；旧整文件虚拟为单 chunk
  - `Segments(chunkSha)`：按 `file_chunk_sha` 返回 `[]Segment{FileSha, Index, Off, N, ChunkSha}`
  - `OpenChunk(fileSha, idx)`：返回 `core.Chunk` + `io.ReadCloser`
- 存储：`blobs/<sha[:2]>/<sha>`、`tmp/`、`blob.db`（`blob` / `file_manifest` / `file_chunk`，WAL，`busy_timeout=5000`，`SetMaxOpenConns(1)`）。
- 行为：旧整文件 blob 无 manifest 行时虚拟单 chunk（`idx=0, off=0, n=size, sha=file_sha`）；外部 ref 打开后对同一 fd 校验 size/mtime，失败统一 `NOT_FOUND` 且不回退 manifest；CAS 优先（copy 写同一内容会清 `ext_path`）；copy 模式 chunk 行每 256 块短事务提交，最后短事务写 manifest + `file_chunk`。
- 不做什么：合集、网络、删除/GC、调度。
- 测试：`go test ./blob/`。

## 3. `net`（L1）

- 文件：`iface.go`、`link.go`、`identity.go`、`session.go`、`peerjs.go`、`ice.go`、`transport_quic.go`、`transport_hy2.go`、`mux.go`、`netfix.go`、`memnet/`。
- 接口：`Stream`、`Session`、`Config`（含 `Cert *tls.Certificate` 节点身份证书；空则用临时随机 Ed25519 证书并按之重算 peerID）、`DialOptions`、`Event`、`Link`（`New/Start/Accept/Dial/Addr/Close`）、`Transport`。
- 身份绑定（`net/identity.go`）：quic / hy2 服务端证书由 `Config.Cert` 提供（`identity.Key.TLSCertificate()` 签发的 Ed25519 自签证书），客户端 `VerifyPeerCertificate` 由证书公钥重算 nodeID，必须等于拨号目标 peerID；classic ctl init 带 `{id, pk, fp, sig}`（`sig = Ed25519.Sign(sk, "p2pdrive/dtls/v1|<nodeID>|<fp>")`），对端校验签名、nodeID 与期望 peerID 一致、`fp` 等于实测对端 DTLS 证书 sha256 指纹；浏览器省略这组字段时只靠 DTLS + SDP 指纹。
- 信令与握手：
  1. 连接 PeerJS 兼容 WS（默认外部 `wss://0.peerjs.com`，`--signal ""` 禁用信令）；
  2. OFFER metadata `p2pd/1;proto=<p>[;auth=<hex>]`，`auth = hex(HMAC-SHA256(secret, "p2pdrive/offer/v1")[:16])`；
  3. listener 用 `Config.Authorize`（`identity.Gate.CheckOffer`）先验，失败回 `LEAVE`，不建 PC、不打洞；
  4. ctl DataChannel（浏览器可用任意 label）上互发 `{"type":"init","proto":"..."}` 与 candidate；
  5. `classic` 直接在 ctl 上跑 9 字节 mux；`quic` / `hy2` 将 pion ICE `*ice.Conn` 适配为 `net.PacketConn` 再跑 quic-go / hysteria。
- 承载：`quic` 默认（TLS 1.3 + 节点 Ed25519 自签证书，ALPN 由 secret 派生）、`hy2`（`--bandwidth` 必填）、`classic`（任何节点可接，浏览器唯一路径）；`--listen` 是 quic/hy2 免信令直连 UDP 监听（默认 `:0`），`classic` 无直连。
- 多路复用（classic）：9 字节帧 `[type:1][streamID:4][len:4][payload]`，大端；type 1=OPEN、2=DATA、3=CLOSE、4=KEEPALIVE、5=KEEPALIVE_ACK、6=RESET；发方奇数流 ID、收方偶数；单流 DATA ≤ 32 KiB；单会话 ≤ 256 流；发送端 4 MiB 高水位 / 1 MiB 低水位背压；KEEPALIVE 15s，45s 无帧判死。
- ICE：`defaultSTUNList` 为 4 个公共 STUN；`--stun` 覆盖（URI 形式 `stun:host:port`）。**不配置 TURN**，无中转兜底。
- 不做什么：网盘语义、身份令牌实现。
- 测试：`go test ./net/`（本机假信令 broker；`-short` 跳 hy2）。

## 4. `identity`（L1）

- 文件：`key.go`、`token.go`、`gate.go`、`invite.go`。
- 公开 API：
  - `LoadOrCreateKey(path)`、`NewEphemeralKey()`、`(*Key).NodeID()`（`hex(sha256(pub))[:32]`）、`Public()`、`Sign(msg)`、`TLSCertificate()`
  - `NewGate(key, Policy{Secret, Open})`、`CheckOffer(meta)`、`AdmitHello(offerMeta, token)`、`IssueToken(scope, ttl)`、`VerifyToken(tok)`（含吊销）、`SetRevokedFile(path)`、`RevokeToken(tok)`、`TokenID(tok)`
  - `Invite{NodeID, Signal, Token, Proto, Direct, Directs}`、`ValidProto(s)`、`(Invite).String()`、`ParseInvite(uri)`
- token：签发只用 `v2.<RawURLEncoding(payload)>.<RawURLEncoding(mac[:16])>`；`payload={"s":"<scope>","e":<exp>}`；`tokenKey = HMAC-SHA256(seed, "p2pdrive/token-key/v2")`，`mac = HMAC-SHA256(tokenKey, "p2pdrive/token/v2\n" + payloadJSON)`；`scope==""` 或 `ttl<=0` → `BAD_REQUEST`；校验只读兼容 `v1`（seed 直接做 key + `"p2pdrive/token/v1\n"`，`e=0` 仍接受），v2 的 `e=0` 拒绝。
- 吊销：`TokenID = hex(sha256(token))[:32]`；`RevokeToken` 立即生效（设为空 → `BAD_REQUEST`；重复幂等），`SetRevokedFile` 载入并启用持久化（每行一个 ID，tmp+rename 原子写，0600）；`VerifyToken` 先验签再查吊销。
- OFFER：`auth` 16 字节 HMAC 截断（32 hex）；语法坏或错 auth → `UNAUTHORIZED`（listener 回 `LEAVE`）；不带 auth 放行到 hello；`AdmitHello` 有 token 验 token，否则合法 auth → `scope="all", ViaPSK=true`，再否则仅 `Policy.Open` 放行（CLI 恒 false）。
- invite `p=`：`quic|hy2|classic`（小写），非法 → `BAD_REQUEST`；缺省视作 `quic`。
- 不做什么：账号、按人吊销、网络会话。
- 测试：`go test ./identity/`。

## 5. `library`（L2）

- 文件：`api.go`、`library.go`、`path.go`、`share.go`、`lock_unix.go`、`lock_windows.go`。
- 公开 API：`Open(dir)`；`PutCollection` / `AddEntry` / `GetCollection` / `ListCollections` / `DeleteCollection`；`SnapshotFor(scope)` / `Allows(scope, sha) (bool, error)` / `ValidScope(scope) error`；`ValidName(name)` / `ValidEntryPath(p)` / `SafeDest(outDir, entryPath)`。
- 存储：`collections/<name>.json` 原子写，`.lock` 串行读改写；快照本身不缓存。
- allow 缓存：`allowCache[scope] = {sig, set}`（`sync.Mutex`，上限 128 条，超限重建）；`sig` 来自廉价指纹（`all` = `collections/*.json` 的 name+mtime+size；单合集 = `stat` 该文件），命中时零 JSON 解析/零 entries 扫描，合集增删或重写后自动失效。`Allows` 不在 scope → `(false, nil)`，scope 非法 / 合集缺失 / JSON 损坏 → `(false, error)` 保留错误码。
- `ValidScope`：`""`/`all` 合法；否则 `parseRoot` + 读合集（缺失 `NOT_FOUND`、格式坏 `BAD_REQUEST`）。
- scope：`all`/`""` 全量；`col[/prefix]` 按路径段边界过滤；`Version = hex(sha256("scope="+scope+"\n"+json.Marshal(cols)))[:16]`，cols 按 Name、entries 按 Path 排序，空合集不输出。
- 路径：`ValidName` = `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`；`ValidEntryPath` 拒绝对路径、`..`、反斜杠、控制字符、Windows 非法字符/保留名/8.3 短名、尾随空格/点等；`SafeDest` 再拒 symlink 越界。
- 测试：`go test ./library/`。

## 6. `transfer`（L2）

- 文件：`manager.go`、`source.go`、`save.go`、`chunked.go`、`chunk_save.go`。
- 接口与类型：
  - `Source{Name(); Open(ctx, sha, off)}`、`LocalSource`、`PeerStreamer{BlobOpen}`、`PeerSource`、`FindEntry(snap, "col/path")`
  - `ChunkSource{OpenChunk(ctx, fileSha, idx)}`、`ChunkProvider{ChunkSource; FetchManifest(ctx, fileSha) (core.FileManifest, error)}`、`ChunkTask`、`ChunkFetcher{Source}`
  - `Options{Sources, MaxJobs, OnEvent, Buffer, ChunkProviders, ChunkConcurrency, ChunkMaxAttempts}`
  - `NewManager(opts)`、`Save(ctx, jobPath, entry, dst)`、`List/Get/Cancel/Wait`
- 状态机：`queued → running → done | failed | canceled`；每任务 1 goroutine，默认并发 2；进度按 200ms 节流；`Wait` 等终态。
- 顺序路径 `saveOne`：`.part` 大小续传；`> size` 截断重置；`== size` 跳过源直接校验；整文件 sha256 + size 校验通过后 `os.Rename`；失败保留 `.part` 可重试（校验不符除外）；取消保留 `.part`。
- 分块路径 `tryChunkSave`：调用方只在对端声明 `chunk.v1` 时提供 `ChunkProvider`；从 provider 取 manifest，校验 `fileSha`/`size` 匹配后交给 `ChunkFetcher`；取不到或元数据不匹配回退 `saveOne`，`ChunkFetcher.Fetch` 一旦开始失败则任务直接 failed。`ChunkFetcher` 默认并发 4、每块最多 3 次尝试；读块用 `io.LimitReader(rc, N+1)`，长度/sha 必须精确匹配；`.part.state` 位图续传（元数据不一致或 `.part` 大小不等即清空重来，state 原子 rename）；空文件显式 0 字节落盘；全部完成后整文件 sha 校验再 rename；不可重试错误立即失败。
- 落盘位置只由调用方 `dst` 决定；调用方须先经 `library.SafeDest`。
- 依赖：只 `core` + stdlib，不 import `rpc`/`blob`/`library`。
- 测试：`go test ./transfer/...`。

## 7. `rpc`（L2）

- 文件：`server.go`、`client.go`。
- 服务端 `NewServer(Deps{NodeID, Proto, Caps, Store, Lib, Gate, Logger})`；`ServeSession(ctx, sess)`；每流一个请求。`Caps` 缺省 `["sha256","range","share.page.v1"]`；`Store` 实现 `ChunkStore` 时追加 `chunk.v1`。
- Store 端口：`Stat`、`Open`；可选 `ChunkStore{ManifestPage, OpenChunk}`，实现时 `hello.caps` 自动追加 `chunk.v1`。`Library` 端口：`SnapshotFor(scope)`、`Allows(scope, sha) (bool, error)`。
- 客户端：`Dial(ctx, sess, ClientOptions{Token, Caps, ExpectedNodeID})`（立刻 hello）、`Node()`、`Scope()`、`ShareGet`（对端声明 `share.page.v1` 时自动翻页并按合集名合并；页间 version 漂移整体重拉 ≤3 次；旧服务端走整份）、`BlobOpen`、`Ping`、`Close`；分块扩展：`ChunkManifest`、`FetchManifest`（自动分页）、`OpenChunk`、`HasCap`。
- 方法：核心 `hello` / `share.get`（可选 `after`/`limit` 游标分页，回包 `next`）/ `blob.open` / `ping`；扩展 `x.chunk.manifest` / `x.chunk.open`。权限统一走 `checkAllow`：`Allows` 返回 `(false, nil)` → `NOT_FOUND`；返回 error（scope 非法 / 合集缺失 / JSON 损坏）→ 原样返回该错误码；不按裸 `chunk_sha` 查询。
- 行为：hello 前调其它方法 → `UNAUTHORIZED`；重复 hello → `BAD_REQUEST`；版本不匹配/坏帧/未知方法 → `UNSUPPORTED`；`blob.open` 空文件与 range 边界按 `wire.md`；`Client.BlobOpen`/`OpenChunk` 返回限长 reader，读不满 EOF → `io.ErrUnexpectedEOF`；Close 取消流。
- 不做什么：HTTP/UI/admin 动词、重试重连（归 `net`/`transfer`）。
- 测试：`go test ./rpc/...`。

## 8. `api`（L3）

- 文件：`server.go`、`routes.go`、`web.go`、`static.go`、`events.go`、`api_test.go`、`web_test.go`。
- 端口：`Key`、`TokenIssuer`、`TokenRevoker`（可选，`identity.Gate` 满足）、`ScopeValidator`（可选，`*library.Library` 满足）、`Store{Put, PutRef, Open}`、`Library`（CRUD + `SafeDest`，可选 `CollectionUpdatedAt`）、`TransferManager`、`PeerResolver`、`NodeInfo`、`ConsoleFS`。
- 鉴权：`Token != ""` 时接受 `Authorization: Bearer` / `?token=` / `pd_admin` cookie（常量时间比较）；`Token == ""` 时只允许回环 RemoteAddr。非回环监听且 `Token == ""` → `Serve` 直接报错。
- 管理台：`/` 与 `/__web/*` 不先要求 token（便于登录框），但无 token 模式仍限回环；`POST /__web/login` 下发 `pd_admin`（HttpOnly, SameSite=Strict, Path=/）；旧 `/console/*` 鉴权后 301 到 `/`。
- 路由：
  - `GET /api/node`
  - `POST /api/ingest`：raw body 流式 `Put`（可带 `?collection=&path=`）；`application/json {localPath, collection?, path?}` 走 `PutRef`
  - `GET /api/collections`、`GET/PUT/DELETE /api/collections/{name}`
  - `GET/HEAD /api/collections/{name}/download?path=` → attachment + octet-stream + 单段 Range（从 `Store.Open` 读）
  - `POST /api/share/token` `{scope, ttlSec}`（`scope` 必填，签发前经 `Lib.ValidScope`；`ttlSec` 必须 `1..maxTokenTTLSec`（10 年）；只签发 v2 token）
  - `POST /api/share/token/revoke` `{token}`（空 → 400；成功 → 204；调用 `Deps.TokenRevoke.RevokeToken`，之后该 token 的 hello 一律 401）
  - `GET/POST /api/transfers`、`GET/HEAD /api/transfers/{id}/download`（仅 `done`）、`DELETE /api/transfers/{id}`
  - `GET /api/events`（SSE，25s `: ping`）
- 错误映射：`BAD_REQUEST→400`、`UNAUTHORIZED→401`、`NOT_FOUND→404`、`RANGE→416`、`UNSUPPORTED→422`、`INTERNAL→500`。
- 测试：`go test ./api/`。

## 9. `web`（L3）

- 目录（全部在 `1214`）：
  - `sdk/`：零依赖 ESM。`index.js`（`connect(uri, opts) → Client`：`node/scope/hasCap/share/open/save/ping/close`；P1a `reconnect()` + `_resumableBody`；P1b `listPending/exportPending/deletePending`，`save(path,{resume:true})` 走暂存续传；`chunk.v1` 时 manifest + `x.chunk.open` 逐块校验，旧节点或 `off>0` 回退 `blob.open`；`ChunkBodyReader` 整块缓冲、单块重试默认 3 次）；`invite.js`（`parseInvite` 结果含 `proto`，来自 `p=`）；`signal.js`、`rtc.js`（`classic`，DataChannel `ctl` + JSON init）、`mux.js`（9 字节帧）、`rpc.js`（4 方法 + `x.chunk.*`；`shareGet()` 支持 `share.page.v1` 自动翻页，`SHARE_PAGE_CAP` / `SHARE_PAGE_DEFAULT = 512`）、`sha256.js`、`save.js`（File System Access API 流式写盘，缺 API 回退 Blob 校验后下载）、`resume.js`（P1b 路线 A：OPFS `.part` + IndexedDB 元数据，Worker 同步句柄，`stageToPart/exportStaged`）、`errors.js`。
  - `panel/panel.html`：由 `build.mjs` 将 SDK 内联的单文件浏览器控制台（`save` 默认直接保存，不启用 `resume`）。
  - `console/`：本地管理台静态资源（`index.html` / `console.css` / `console.js` / `embed.go` 内嵌进二进制），只调本地 `api`。

- 浏览器约束：只能走 `classic`；`showSaveFilePicker` 不可用时回退为内存 Blob（大文件建议用支持该 API 的 Chromium）。

- 测试：`node --test web/sdk`（仅 CI）。覆盖 sha256、invite、mux 字节对拍、rpc、signal/rtc 伪实现、save 双路径、client chunk/blob 回退、P1a 重连续传、P1b OPFS/内存 store 刷新续传与导出、panel 内联一致性。

## 10. `cmd/p2pdrive`（L3）

- 文件：`main.go`、`cli.go`、`serve.go`、`remote.go`、`chunk.go`、`adapters.go`、`cli_test.go`。
- 子命令：`serve / id / ingest / token / manifest / segments / ls / pull`；全部 flag 与默认值见 `docs/cli.md`。
- `serve` 接线：`identity.LoadOrCreateKey` → `NewGate`（`SetRevokedFile(<storage>/revoked-tokens.txt)`）→ `key.TLSCertificate()` → `blob.Open` → `library.Open` → `transfer.NewManager`（`LocalSource` + `peerRegistry`、`ChunkProviders: [peerRegistry]`）→ `net.New`（`Authorize: gate.CheckOffer`、`Cert: &nodeCert`）→ `rpc.NewServer`（`rpcStore` 适配 `Store` + `ManifestPage/OpenChunk`）→ `api.New`（`TokenRevoke: gate`、`ConsoleFS: console.FS`）；启动 `link.Start/Accept`、`apiSrv.Serve`。`NodeInfo` caps 固定 `["sha256","range","chunk.v1","share.page.v1"]`。
- `ls` / `pull`：`dialInvite` = `ParseInvite` → 按 `dialProtoCandidates(--proto, inv)` 逐个协议尝试（显式 `--proto` > invite `p=` > `[quic, classic]`）→ `dialLink`（`identity.NewEphemeralKey` + `TLSCertificate` 作为拨号端身份，`net.New` 带 `Cert`，`link.Dial` 20s 超时）→ `rpc.Dial(token, ExpectedNodeID=inv.NodeID)`（链路建立后 hello 失败不再换协议）；`pull` 在 `HasCap("chunk.v1")` 时注入 `opts.ChunkProviders = []{cl}`，落盘经 `library.SafeDest(*out, entryPath)` 保留 `<collection>/<entrypath>`。
- 端口适配（`adapters.go`）：`rpcStore`、`rpcGate`、`apiLibrary`（内嵌 `*library.Library`，满足 `ScopeValidator`）、`apiTransfer`、`peerRegistry`（实现 `transfer.Source`、`transfer.ChunkProvider`，按 blob sha 索引在途 `rpc.Client`，`FetchManifest` 先检查对端 `HasCap("chunk.v1")`）、`apiPeerResolver`（`P2PDRIVE_PULL_PROTO` 默认空，经 `dialProtoCandidates` 按 invite `p=` 或 `quic → classic` 尝试；`secret` 取自 `serve --secret`）。
- 退出码：0 成功、1 运行错、2 用法错。

## 11. 一次 `pull` 的完整调用链

```
cmdPull
 ├─ dialInvite: identity.ParseInvite → net.Link.Dial → rpc.Dial(hello)
 ├─ share.get → FindEntry → library.SafeDest(out, path)
 ├─ transfer.Manager.Save
 │    ├─ 对端 caps 有 chunk.v1：注入 ChunkProvider → tryChunkSave
 │    │    → x.chunk.manifest 分页拉齐 → 校验 sha/size
 │    │    → ChunkFetcher.Fetch: 4 并发 x.chunk.open + LimitReader(N+1) + 逐块 sha
 │    │    → .part.state 位图续传 → 整文件 sha → rename
 │    └─ 旧对端 / 取不到 manifest / 元数据不匹配：回退 saveOne: PeerSource.BlobOpen(sha, off, n) → .part 顺序续传
 └─ Wait → 成功打印 "done <bytes> bytes sha=ok"
```

> `share.get` 在 `pull` 中由 `rpc.Client.ShareGet` 自动按 `share.page.v1` 翻页合并，调用方看到的仍是完整快照。

## 12. 测试矩阵

| 范围 | 方式 | 覆盖 |
|---|---|---|
| `go` job | `go mod tidy` 检查 / gofmt / build / vet / test / check-deps | 各模块单测、依赖方向 |
| `web` job | `node --test web/sdk` | SDK 纯函数、rpc、chunk 回退、保存 |
| `e2e` job | `scripts/e2e.sh` + `scripts/smoke-perf.sh` | 真实节点 List / Pull（分块 + 续传）/ BrowserSave（headless Chrome）；32 MiB 回环 QUIC 吞吐冒烟 |

本地不跑 Go/Node 测试（CI-only 约束）；详见 `.github/workflows/ci.yml`。