# 安全模型（1214）— 1 页速览

> 冻结契约：`约定.md` §7；实现：`docs/spec/modules.md` §4（identity）、§3（net）。

## 1. 两把钥匙

| 钥匙 | 形态 | 用途 |
|---|---|---|
| `secret`（PSK） | 节点配置字符串（`--secret`） | 节点级；OFFER 先验（错即 LEAVE）；管理 / 上传会话 |
| `share token` | `v1.<b64url(payload)>.<b64url(mac[:16])>` | 只读；自包含 `scope` + `exp`，换 token 即吊销该 scope |

- token：`payload = {"s":"<scope>","e":<exp unix，0=永不过期>}`（紧凑 JSON，字段顺序 `s` 在前 `e` 在后）；
  `mac = HMAC-SHA256(nodeKey, "p2pdrive/token/v1\n" + payload)`，取前 16 字节。
- 校验：拆三段 → 重算 MAC → `hmac.Equal` → 解析 → 过期检查；任何格式错统一 `UNAUTHORIZED`（不区分原因）。
- OFFER metadata：`p2pd/1;proto=<p>;auth=<hex>`，`auth = hex(HMAC-SHA256(secret, "p2pdrive/offer/v1"))[:32]`；
  `CheckOffer` 常量时间比对；`secret == ""` 而 meta 带 `auth` → 拒；错 auth → `LEAVE`，**不建 WebRTC、不打洞**。
- `AdmitHello(offerMeta, token)`：token 非空 → `VerifyToken`；否则要求 OFFER 带合法 auth → `Caller{Scope:"all", ViaPSK:true}`；否则 `UNAUTHORIZED`。

## 2. 节点身份

- Ed25519 keypair；`nodeID = hex(sha256(publicKey))[:32]`（128 bit 指纹，pin 在 invite URI 里）。
- invite：`p2pdrive://<nodeID>?s=<signal>&t=<token>&d=<host:port>`（`s` / `t` / `d` 可省）。
- QUIC / hy2 数据面 TLS 1.3 自签证书；QUIC ALPN = `"p2pd-" + hex(sha256(secret))[:16]`（空 secret 用固定串）；hy2 Auth 比对 secret。

## 3. 暴露面规则

- 默认只监听 `127.0.0.1`；**非回环监听必须 `adminToken`**。
- 预览 / 下载响应强制 `Content-Disposition: attachment`，不按扩展名回 `Content-Type`。
- 查询侧：`core.ValidHash` 校验 sha（防穿越）；落盘侧：路径必须经 `library.SafeDest`（拒 `..`、绝对路径、symlink 越界）。
- 不做：账号、用户目录、JWT、按人吊销。

## 4. 5 条安全硬测试（D5 QA 验收）

1. 路径穿越（查询侧）：`ValidEntryPath` 脏输入全拒；
2. 路径穿越（落盘侧）：`SafeDest` 拒 `..` / symlink 越界；
3. token 伪造 / 过期 → `UNAUTHORIZED`；
4. 错 secret → `LEAVE`（无 ICE 流量）；两端 proto 不一致必拒；
5. 非回环监听无 `adminToken` → 403；预览 / 下载强制 `Content-Disposition: attachment`。