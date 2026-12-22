# identity

L1 端口适配层：节点身份（Ed25519）、准入策略（PSK / share token）、invite URI 编解码。

## 职责

- 节点密钥：32 字节 seed 落盘（hex + 换行，0600，父目录 0700），派生公钥与 NodeID（公钥指纹）。
- 准入闸门：OFFER 先验（PSK HMAC），会话 hello 二次判（token / PSK / Open）。
- share token：自包含 HMAC 令牌，带 scope 与过期时间。
- invite URI：`p2pdrive://<nodeID>?s=<signal>&t=<token>&d=<host:port>` 编解码。

## 接口签名

```go
type Key struct{ /* ed25519.PrivateKey */ }
func LoadOrCreateKey(path string) (*Key, error)
func (k *Key) NodeID() string            // hex(sha256(pub))[:32]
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

## 依赖

- 标准库 + L0 `core`（错误码与 `core.E`）；不设包级可变全局变量。
- **HMAC key 约定**：节点密钥的 32 字节 **seed**（与 key 文件里那 32 字节一致），不是公钥。
- token 格式：`v1.<base64url(payload)>.<base64url(mac[:16])>`
  - payload = `{"s":"<scope>","e":<exp unix，0=永不过期>}`
  - mac = HMAC-SHA256(seed, `"p2pdrive/token/v1\n"` + payloadJSON)，取前 16 字节
  - 两段 base64 均用 RawURLEncoding；`ttl <= 0` 即 e=0（永不过期）。
- offer auth：`auth` = hex(HMAC-SHA256(secret, `"p2pdrive/offer/v1"`)[:16])。

## 不做什么

账号 / 注册 / 用户目录 / JWT / 按人吊销；网络会话与打洞（net）；文件与合集语义（library / transfer）。

## 合约测试

```sh
go test ./identity/
```
