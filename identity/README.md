# identity（L1）

节点身份（Ed25519）、准入闸门（PSK / share token）、invite URI 编解码。

## 职责

- 节点密钥：32 字节 seed 落盘（hex + 换行，0600，父目录 0700），派生公钥与 `nodeID = hex(sha256(pub))[:32]`。
- 准入：OFFER 先验（PSK HMAC）+ hello 二次判（token / PSK / Open）。
- share token：自包含 HMAC 令牌，带 scope 与过期时间。
- invite URI：`p2pdrive://<nodeID>?s=<signal>&t=<token>&d=<host:port>`。

## 接口签名

```go
type Key struct{ /* ed25519.PrivateKey */ }
func LoadOrCreateKey(path string) (*Key, error)
func (k *Key) NodeID() string
func (k *Key) Public() ed25519.PublicKey
func (k *Key) Sign(msg []byte) []byte

type Policy struct { Secret string; Open bool }
type Caller struct { Scope string; ViaPSK bool }
type Gate struct{ /* key, policy */ }
func NewGate(key *Key, p Policy) *Gate
func (g *Gate) CheckOffer(meta string) error
func (g *Gate) AdmitHello(offerMeta, token string) (Caller, error)
func (g *Gate) IssueToken(scope string, ttl time.Duration) (string, error)
func (g *Gate) VerifyToken(tok string) (Caller, error)

type Invite struct { NodeID, Signal, Token, Direct string }
func (i Invite) String() string
func ParseInvite(uri string) (Invite, error)
```

## 行为要点

- **HMAC key = 节点密钥的 32 字节 seed**（与 key 文件内容一致），不是公钥。
- token：`v1.<RawURLEncoding(payload)>.<RawURLEncoding(mac[:16])>`；payload `{"s":"<scope>","e":<exp>}`；`mac = HMAC-SHA256(seed, "p2pdrive/token/v1\n"+payloadJSON)` 截前 16 字节；`ttl<=0` → `e=0`（永不过期）；校验失败统一 `UNAUTHORIZED`。
- OFFER：`p2pd/1;proto=<p>[;auth=<hex>]`；`auth = hex(HMAC-SHA256(secret, "p2pdrive/offer/v1")[:16])`（32 个 hex 字符）。语法坏或带 auth 但校验失败 → `UNAUTHORIZED`；不带 auth 可进入 hello 阶段。
- `AdmitHello`：token 非空 → `VerifyToken`；否则必须 OFFER 带合法 auth → `Caller{Scope:"all", ViaPSK:true}`；再否则仅 `Policy.Open=true` 放行（CLI 恒 false）→ 拒绝。

## 不做什么

账号 / 注册 / 用户目录 / JWT / 按人吊销 / 单 token 黑名单；网络会话与打洞；文件与合集语义。

## 合约测试

`go test ./identity/`（仅 CI）：key/token/invite/gate 单测，覆盖 token 伪造/过期、OFFER auth 校验、`AdmitHello` 分支。