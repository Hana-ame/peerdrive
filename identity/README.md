# identity（L1）

节点身份（Ed25519）、准入闸门（PSK / share token）、invite URI 编解码。

## 职责

- 节点密钥：32 字节 seed 落盘（hex + 换行，0600，父目录 0700），派生公钥与 `nodeID = hex(sha256(pub))[:32]`；`*Key` 同时能签发数据面 TLS 证书（`net.Config.Cert`）。
- 准入：OFFER 先验（PSK HMAC）+ hello 二次判（token / PSK / Open）。
- share token：自包含 HMAC 令牌（v2，`scope` + 必填 TTL），带单 token 吊销（`*Gate` 满足 `api.TokenRevoker`）。
- invite URI：`p2pdrive://<nodeID>?s=<signal>&t=<token>&d=<host:port>[&p=<proto>]`。

## 接口签名

```go
type Key struct{ /* ed25519.PrivateKey */ }
func LoadOrCreateKey(path string) (*Key, error)
func NewEphemeralKey() (*Key, error)                       // 临时身份（不出盘；拨号端等）
func (k *Key) NodeID() string
func (k *Key) Public() ed25519.PublicKey
func (k *Key) Sign(msg []byte) []byte
func (k *Key) TLSCertificate() (tls.Certificate, error)    // 节点密钥签的 Ed25519 自签证书（net.Config.Cert）

type Policy struct { Secret string; Open bool }
type Caller struct { Scope string; ViaPSK bool }
type Gate struct{ /* key, policy, revoked */ }
func NewGate(key *Key, p Policy) *Gate
func (g *Gate) CheckOffer(meta string) error
func (g *Gate) AdmitHello(offerMeta, token string) (Caller, error)
func (g *Gate) IssueToken(scope string, ttl time.Duration) (string, error)
func (g *Gate) VerifyToken(tok string) (Caller, error)     // 含吊销检查
func (g *Gate) SetRevokedFile(path string) error
func (g *Gate) RevokeToken(tok string) error               // 空 → BAD_REQUEST；幂等
func TokenID(tok string) string                            // hex(sha256(tok))[:32]

type Invite struct { NodeID, Signal, Token, Proto, Direct string; Directs []string }
func ValidProto(s string) bool                             // quic | hy2 | classic
func (i Invite) String() string
func ParseInvite(uri string) (Invite, error)
```

## 行为要点

- **token v2（签发只用 v2）**：`v2.<RawURLEncoding(payload)>.<RawURLEncoding(mac[:16])>`；payload `{"s":"<scope>","e":<exp>}`；HMAC 子密钥从节点 seed 派生：`tokenKey = HMAC-SHA256(seed, "p2pdrive/token-key/v2")`，`mac = HMAC-SHA256(tokenKey, "p2pdrive/token/v2\n"+payloadJSON)` 截前 16 字节。Ed25519 签名私钥与 token HMAC 不再共用同一份 key。
- `IssueToken`：`scope` 为空或 `ttl<=0` → `BAD_REQUEST`（不再签发永不过期 token）。`VerifyToken`：v2 的 `e=0` 拒绝；`e>0 && e<now` 拒绝。
- v1（旧 token）只读兼容：`seed` 直接做 key + `"p2pdrive/token/v1\n"`，`e=0` 永不过期继续接受；任何校验失败统一 `UNAUTHORIZED`。
- 吊销：`TokenID(tok) = hex(sha256(tok))[:32]`；`RevokeToken` 把 TokenID 记入内存集合，设置了吊销文件（`serve` 用 `<storage>/revoked-tokens.txt`）时以 `tmp+rename` 原子写（0600，排序，每行一个）；`VerifyToken` 先验签再查吊销集。空 token → `BAD_REQUEST`，重复吊销幂等。
- `TLSCertificate()`：CN=`p2pd`，NotBefore 提前 1h、10 年有效，KeyUsage=DigitalSignature，ExtKeyUsage=ServerAuth+ClientAuth，Ed25519 自签（由节点密钥签发）。
- OFFER：`p2pd/1;proto=<p>[;auth=<hex>]`；`auth = hex(HMAC-SHA256(secret, "p2pdrive/offer/v1")[:16])`（32 个 hex 字符）。语法坏或带 auth 但校验失败 → `UNAUTHORIZED`；不带 auth 可进入 hello 阶段。
- `AdmitHello`：token 非空 → `VerifyToken`；否则必须 OFFER 带合法 auth → `Caller{Scope:"all", ViaPSK:true}`；再否则仅 `Policy.Open=true` 放行（CLI 恒 false）→ 拒绝。
- invite `p=`：小写 `quic|hy2|classic`，非法值 `ParseInvite` 返回 `BAD_REQUEST`；缺省视作 `quic`（`Invite.Proto == ""`）。

## 不做什么

账号 / 注册 / 用户目录 / JWT / 按人吊销；网络会话与打洞；文件与合集语义。

## 合约测试

`go test ./identity/`（仅 CI）：key/token/invite/gate 单测，覆盖 token 伪造/过期/非正 TTL/v1 兼容/吊销、OFFER auth 校验、`AdmitHello` 分支、invite `p=` 参数、`TLSCertificate`。