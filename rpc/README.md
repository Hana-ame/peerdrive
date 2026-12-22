# rpc（L2）— drive 协议 v1（4 个方法）

一条流一个请求：首帧 = 4 字节 BE 长度 + JSON（`core.WriteMsg` / `core.ReadMsg`）；成功响应无信封 `{"ok":true,...}`，
错误 `{"ok":false,"code","msg"}`；`blob.open` 成功后同一流紧跟 `n` 字节原始数据。冻结契约见 `docs/spec/wire.md`。

- `server.go` — `Server` / `Deps` / `NewServer` / `ServeSession` / `handleStream`（hello / share.get / blob.open / ping）
- `client.go` — `Client` / `Dial` / `Node` / `Scope` / `ShareGet` / `BlobOpen` / `Ping` / `Close`

```go
type Library interface { // 消费方声明；*library.Library 直接满足
	SnapshotFor(scope string) (core.ShareSnapshot, error)
	Allows(scope string, sha core.Hash) bool
}
type Store interface { // 消费方声明：Stat 只要 size
	Stat(sha core.Hash) (StoreInfo, error)
	Open(sha core.Hash, off, n int64) (io.ReadCloser, error)
}
type Gate interface { // 消费方声明：AdmitHello(offerMeta, token) → Caller{Scope, ViaPSK}
	AdmitHello(offerMeta, token string) (Caller, error)
}
type Deps struct {
	NodeID, Proto string
	Caps          []string // 默认 ["sha256","range"]
	Store         Store
	Lib           Library
	Gate          Gate
	Logger        *slog.Logger
}
func NewServer(d Deps) *Server
func (s *Server) ServeSession(ctx context.Context, sess net.Session) error
type ClientOptions struct{ Token string; Caps []string } // Caps 默认 ["range"]
func Dial(ctx context.Context, sess net.Session, o ClientOptions) (*Client, error) // 立刻 hello；失败关 sess
func (c *Client) Node() core.NodeInfo
func (c *Client) Scope() string
func (c *Client) ShareGet(ctx context.Context) (core.ShareSnapshot, error)
func (c *Client) BlobOpen(ctx context.Context, sha core.Hash, off, n int64) (io.ReadCloser, error)
func (c *Client) Ping(ctx context.Context) (time.Duration, error)
func (c *Client) Close() error
```

## 行为要点

- hello 之前调其它方法 → `UNAUTHORIZED`；重复 hello → `BAD_REQUEST`；`hello.v` / `req.v != 1` → `UNSUPPORTED`；坏帧 / 未知方法 → `UNSUPPORTED`。
- `hello`：`Gate.AdmitHello(sess.OfferMeta(), token)` 换 caller（per-session），回 `{node:{nodeId,proto,caps},scope}`。
- `blob.open`：先 `Lib.Allows(scope, sha)`（否 → `NOT_FOUND`，不暴露"存在但无权"）→ `Store.Stat` → `off<0||off>size` → `RANGE`；
  `n<=0` = 到末尾，`n` clamp 到 `size-off`；写 header 后 `io.CopyN`，中段错直接关流；空 blob `off==0` → `n:0` 0 字节，`off>0` → `RANGE`。
- client `BlobOpen` 返回限长 `ReadCloser`：最多读 `header.n` 字节，读不满却 EOF → `io.ErrUnexpectedEOF`；`Close` 关流 = 取消。

## 依赖 / 不做什么

依赖 `core`、`net`（`Session` / `Stream`）；不 import `blob` / `library` / `identity`（消费方接口，wiring 时适配）。
不做：HTTP / UI / admin 动词 / `x.*` 扩展方法实现（只回 `UNSUPPORTED`）/ 重试与重连（归 `net`）。

## 合约测试

CI：`go test ./rpc/...`（本地不 build）。`net/memnet` + fake Gate/Lib/Store 覆盖：4 方法全链路、hello 前 `UNAUTHORIZED`、
错/过期/伪造 token、越权 sha `NOT_FOUND`、range 边界（含空 blob）、协议错误码、截断流 `ErrUnexpectedEOF`、`Close` 取消流、并发流、client×transfer.PeerSource 联调。