# rpc（L2）— drive 协议 v1（核心 4 方法 + `x.chunk.*`）

一条流一个请求：首帧 = 4 字节 BE 长度 + JSON（`core.WriteMsg` / `core.ReadMsg`）；成功响应 `{"ok":true,...}` 平铺，错误 `{"ok":false,"code","msg"}`；`blob.open` / `x.chunk.open` 后同一流紧跟原始字节。冻结契约见 `docs/spec/wire.md`。

- `server.go` — `Server` / `Deps` / `NewServer` / `ServeSession` / `handleStream`
- `client.go` — `Client` / `Dial` / `Node` / `Scope` / `ShareGet` / `BlobOpen` / `Ping` / `Close` / `ChunkManifest` / `FetchManifest` / `OpenChunk` / `HasCap`

```go
type Library interface {
    SnapshotFor(scope string) (core.ShareSnapshot, error)
    Allows(scope string, sha core.Hash) bool
}
type Store interface { // *blob.Store 通过 cmd 适配器满足
    Stat(sha core.Hash) (StoreInfo, error)
    Open(sha core.Hash, off, n int64) (io.ReadCloser, error)
}
type ChunkStore interface { // 可选；实现时 hello.caps 自动追加 chunk.v1
    ManifestPage(fileSha core.Hash, after, limit int) (core.ChunkManifestResult, error)
    OpenChunk(fileSha core.Hash, idx int) (core.Chunk, io.ReadCloser, error)
}
type Gate interface {
    AdmitHello(offerMeta, token string) (Caller, error)
}
type Deps struct {
    NodeID, Proto string
    Caps          []string // 默认 ["sha256","range"]；Store 实现 ChunkStore 时追加 "chunk.v1"
    Store         Store
    Lib           Library
    Gate          Gate
    Logger        *slog.Logger
}
type ClientOptions struct{ Token string; Caps []string }

func NewServer(d Deps) *Server
func (s *Server) ServeSession(ctx context.Context, sess net.Session) error
func Dial(ctx context.Context, sess net.Session, o ClientOptions) (*Client, error) // 立刻 hello
```

## 方法

| 方法 | 说明 |
|---|---|
| `hello` | `Gate.AdmitHello(sess.OfferMeta(), token)` → `{node:{nodeId,proto,caps},scope}` |
| `share.get` | `Lib.SnapshotFor(scope)` |
| `blob.open` | `Lib.Allows(scope, sha)` → `Store.Stat/Open` → header + 原始字节；chunked 文件由 `blob.Store` 透明拼装 |
| `ping` | `{t: unixnano}` |
| `x.chunk.manifest` | `Lib.Allows(scope, fileSha)` → 分页返回 manifest（默认 256 / 最大 1024） |
| `x.chunk.open` | `Lib.Allows(scope, fileSha)` → 按 `(fileSha, idx)` 返回 header + 原始字节；无裸 `chunk_sha` 入口 |

## 行为要点

- hello 之前其它方法 → `UNAUTHORIZED`；重复 hello → `BAD_REQUEST`；`hello.v` / `req.v != 1`、坏帧、未知方法 → `UNSUPPORTED`。
- 客户端 `BlobOpen` / `OpenChunk` 返回限长 `ReadCloser`：最多读 header 声明的字节数，读不满却 EOF → `io.ErrUnexpectedEOF`；`Close` 关流。
- `FetchManifest` 自动分页并校验页间 `fileSha/size/chunkSize/chunkCount` 一致；`HasCap("chunk.v1")` 用于调用方决定是否走分块。
- 不做 HTTP / UI / admin 动词 / 重试重连（归 `net` / `transfer`）。

## 依赖 / 测试

依赖 `core`、`net`；`blob`/`library`/`identity` 通过消费方接口适配。CI：`go test ./rpc/...` 覆盖核心 4 方法、鉴权/越权、range 边界、分块 manifest 分页与 chunk 读取、截断流、并发流、`UNKNOWN`/错误码。