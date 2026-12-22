# 安全模型（1214）— 1 页速览

> 相关：`约定.md` §7；实现：`identity/gate.go`、`identity/token.go`、`net/link.go`、`net/ice.go`、`api/server.go`、`library`、`blob`。

## 1. 两把钥匙

| 钥匙 | 形态 | 用途 |
|---|---|---|
| `secret`（PSK） | 节点配置字符串 `--secret` | 节点级；OFFER metadata 的 `auth` 先验；带合法 `auth` 且无 token 的 hello 得到 `scope="all", ViaPSK=true` |
| `share token` | `v1.<b64url(payload)>.<b64url(mac[:16])>` | 只读；自包含 `scope` + `exp` |

- token payload：`{"s":"<scope>","e":<exp unix，0=永不过期>}`（字段顺序 `s` 在前 `e` 在后）；`ttl <= 0` 写 `e=0`。
- `mac = HMAC-SHA256(nodeSeed, "p2pdrive/token/v1\n" + payloadJSON)`，取前 16 字节；两段 base64 用 RawURLEncoding。
- 校验：拆三段 → 重算 MAC → `hmac.Equal` → 解析 → 检查 `scope` 非空与过期时间（`e != 0 && e < now` 拒绝）；任何失败统一 `UNAUTHORIZED`，不区分原因。
- OFFER metadata：`p2pd/1;proto=<quic|hy2|classic>[;auth=<hex>]`，`auth = hex(HMAC-SHA256(secret, "p2pdrive/offer/v1")[:16])`（32 个 hex 字符）。
  - `CheckOffer`：语法坏或带 `auth` 但不匹配 → `UNAUTHORIZED` → listener 回 `LEAVE`，不建 WebRTC、不打洞；不带 `auth` 的 metadata 可通过 OFFER 阶段，由 hello 再判 token 或拒。
  - `AdmitHello(offerMeta, token)`：token 非空 → `VerifyToken`；否则要求 OFFER 带合法 `auth` → `Caller{Scope:"all", ViaPSK:true}`；否则仅 `Policy.Open=true` 放行（当前 CLI 恒为 false）→ `UNAUTHORIZED`。

## 2. 节点身份

- Ed25519 keypair 存于 `<storage>/node.key`（32 字节 seed 的 hex + 换行，0600，父目录 0700）。
- `nodeID = hex(sha256(publicKey))[:32]`（128 bit 指纹，pin 在 invite URI 里）。
- invite：`p2pdrive://<nodeID>?s=<signal>&t=<token>&d=<host:port>`（`s`/`t`/`d` 可省）。
- QUIC 数据面 TLS 1.3 自签证书，ALPN = `"p2pd-" + hex(sha256("p2pdrive-quic-alpn:" + secret))[:16]`（空 secret 用固定串）；hy2 使用 hysteria Auth；classic 通过 WebRTC DataChannel（DTLS）承载，协议协商在 ctl 握手 JSON 中完成。
- 可见范围只由 token 的 `scope` 决定（`all` / `collection` / `collection/prefix`），没有独立可见性档位或默认共享配置。

## 3. 暴露面规则

- **本地管理面（`api`）**：默认只监听 `127.0.0.1:7460`。监听非回环地址时必须设置 `--admin-token`，否则 `api.Serve` 直接报错拒绝启动。未设置 token 时，API 与管理台都只允许回环 RemoteAddr 访问（非回环返回 403）。
- **P2P 网络面（`net`）**：直连 UDP 监听由 `--listen` 指定（默认 `:0`，用于 quic/hy2 直连）；信令默认公共 PeerJS `wss://0.peerjs.com`，可用 `--signal` 替换或置空。入站会话先过 OFFER `CheckOffer`，再在 RPC hello 过 token/PSK 准入。
- **下载响应**：`/api/collections/{name}/download` 与 `/api/transfers/{id}/download` 强制 `Content-Disposition: attachment` + `application/octet-stream`，不按扩展名回 `Content-Type`；支持 `HEAD` 与单段 `Range`；只读，不删除源文件或传输目标。
- **路径与哈希**：查询侧先 `core.ValidHash(sha)` 再拼路径；落盘侧必须经 `library.SafeDest`（拒 `..`、绝对路径、已存在父目录段的 symlink）；合集/条目路径经 `ValidName` / `ValidEntryPath` 校验。
- **外部引用完整性**：只有登记进 `blob.db` 的路径才可读；读取时对同一 fd 调 `f.Stat()` 校验 size 与 mtime，缺失/变化/未登记统一 `NOT_FOUND`（404），不回退发送脏字节。
- **分块访问**：`x.chunk.manifest` / `x.chunk.open` 都先按 `(scope, fileSha)` 校验 `Library.Allows`；不提供按裸 `chunk_sha` 的远程入口。
- **不做**：账号、用户目录、JWT、按人吊销、单 token 黑名单。

## 4. 安全硬测试

1. 路径穿越（查询侧）：`ValidEntryPath` 脏输入全拒；
2. 路径穿越（落盘侧）：`SafeDest` 拒 `..` / 绝对路径 / symlink 越界；
3. token 伪造 / 过期 / 篡改 → `UNAUTHORIZED`；
4. 错 secret → OFFER 阶段 `LEAVE`（无 ICE 流量）；两端 proto 不一致必拒；
5. 非回环管理面监听无 `adminToken` → 拒绝启动/403；下载响应强制 attachment。

## 5. 当前限制

- ICE 只配置 STUN（内置公共 STUN 列表，可用 `--stun` 覆盖）；**没有启用 TURN**，也不支持 TURN 凭据/中继配置。`go.mod` 里出现 `pion/turn` 只是 WebRTC 依赖树的间接依赖，不代表本仓库支持 TURN。
- 暂无按单个 token 吊销；只能换新 scope/过期时间或换节点密钥。
- 真实公网 NAT 穿透未做端到端联调。