# 模块设计（1214）：职责 · 实现方式 · API

> 依据：branch `1214` 的 `约定.md`（冻结契约见其 §3–§5）。
> 读法：每节固定三段——**职责 / 实现方式 / API**；文末有「测试矩阵」与「一次 pull 的完整调用链」。
> 例示代码为 Go（除 `web` 为 JS）；签名即契约，实现可改、签名改要走 `v2` 或 ADR。

---

## 0. 总览

### 0.1 依赖图（import 只许向下）

```
cmd/p2pdrive ──► api ──► rpc ──► library ──► blob
                    │       │  └──► identity
                    │       └─────► net
                    └─────► transfer ──(Source 接口来自消费方)──► rpc.Client / blob.Store
web/sdk ──(纯 JS，镜像 core 的类型与 4 个方法)──► rpc 协议
所有模块 ──► core（只 import stdlib）
```

`transfer` 不 import `rpc`：它只认自己声明的 `PeerStreamer` 接口。`net` 不 import 任何业务模块：准入检查用注入的 `Authorize func(string) error`。

### 0.2 一个进程里各模块持有什么

| 模块 | 状态 | 并发模型 |
|---|---|---|
| `blob` | 磁盘 chunk CAS + SQLite（`blob` + `file_manifest` + `file_chunk`） | `database/sql` 单连接（`SetMaxOpenConns(1)`，短事务）；每 `Put`/`Open` 独立 |
| `net` | 1 个 `Link`：信令 WS + 每个 peer 1 条 `Session` | 每会话 1 个 accept 循环 + 每流 1 个 goroutine |
| `identity` | 1 个 Ed25519 key 文件 + `Gate`（无状态） | 无锁 |
| `library` | `collections/*.json`（**不做内存缓存**，每次读盘） | 写用临时文件 + rename；process-safe |
| `transfer` | `map[jobID]Job` + 取消 context；`ChunkFetcher` 无状态（任务级并发） | 每任务 1 goroutine，默认并发 2；ChunkFetcher 默认并发 4 |
| `rpc` | 每会话 `caller`（hello 后固定） | 每流 1 goroutine |
| `api` | `http.Server` + SSE 订阅者表 | 标准 `net/http` |
| `web` | 浏览器内 client | 单线程事件循环 |

### 0.3 通用规矩

- 错误统一 `*core.Error{Code, Msg}`；`core.CodeOf(err)` 取码；底层 err 用 `%w` 包在 Msg 里（不回传调用方以外的细节）。
- 所有阻塞调用带 `ctx context.Context`；日志用 `log/slog`，不引第三方日志库。
- 不设包级全局变量；依赖一律构造函数注入（`New(deps)`）。

---

## 1. `core`（L0）

### 职责

全仓唯一的数据类型、线上信封、错误码；无 IO、无业务。任何两个模块共享的东西只能放这里。

### 文件

```
core/
  types.go    Hash / Entry / Collection / ShareSnapshot / NodeInfo
  chunk.go    Chunk / FileManifest / ChunkManifestParams/Result / ChunkOpenParams/Header
  wire.go     4 个核心方法的入参/回包 struct + WriteMsg / ReadMsg
  errors.go   ErrCode 常量 + Error + E() + CodeOf()
  hash.go     ValidHash()
```

### API（分块契约常量与类型）

```go
const (
	ChunkCaps                = "chunk.v1" // hello.caps 能力位
	ChunkSize                = 1 << 20    // 第一版固定 1 MiB
	ChunkManifestPageDefault = 256
	ChunkManifestPageMax     = 1024
)

type Chunk struct {
	Index int   `json:"i"`
	Off   int64 `json:"off"`
	N     int64 `json:"n"`
	Sha   Hash  `json:"sha"`
}
type FileManifest struct {
	FileSha    Hash    `json:"fileSha"`
	Size       int64   `json:"size"`
	ChunkSize  int64   `json:"chunkSize"`
	ChunkCount int     `json:"chunkCount"`
	Chunks     []Chunk `json:"chunks"`
}
type ChunkManifestParams struct { FileSha Hash `json:"fileSha"`; After int `json:"after,omitempty"`; Limit int `json:"limit,omitempty"` }
type ChunkManifestResult struct { FileSha Hash `json:"fileSha"`; Size, ChunkSize int64; ChunkCount int; Chunks []Chunk; Next int }
type ChunkOpenParams struct { FileSha Hash `json:"fileSha"`; Index int `json:"idx"` }
type ChunkOpenHeader struct { FileSha Hash `json:"fileSha"`; Index int `json:"idx"`; Sha Hash `json:"sha"`; Size int64 `json:"size"` }
```

### API

```go
package core

const ProtocolVersion = 1

type Hash string // 64 位小写 hex（sha256）

type Entry struct {
	Path string `json:"path"` // 相对合集根，'/' 分隔，禁止 .. / 绝对路径 / 反斜杠
	Sha  Hash   `json:"sha"`
	Size int64  `json:"size"`
}

type Collection struct {
	Name    string  `json:"name"`
	Entries []Entry `json:"entries"` // 永远按 Path 排序
}

type ShareSnapshot struct {
	Version     string       `json:"version"` // 16 hex：sha256(canonical(scope+collections))[:16]
	Collections []Collection `json:"collections"`
}

type NodeInfo struct {
	NodeID string   `json:"nodeId"` // 32 hex
	Proto  string   `json:"proto,omitempty"`
	Caps   []string `json:"caps"`
}

type ErrCode string

const (
	ErrBadRequest   ErrCode = "BAD_REQUEST"
	ErrUnauthorized ErrCode = "UNAUTHORIZED"
	ErrNotFound     ErrCode = "NOT_FOUND"
	ErrRange        ErrCode = "RANGE"
	ErrUnsupported  ErrCode = "UNSUPPORTED"
	ErrInternal     ErrCode = "INTERNAL"
)

type Error struct {
	Code ErrCode `json:"code"`
	Msg  string  `json:"msg"`
}

func (e *Error) Error() string
func E(code ErrCode, format string, args ...any) *Error
func CodeOf(err error) ErrCode // errors.As；未分类 → ErrInternal

func ValidHash(h Hash) bool // len==64 且全 [0-9a-f]

// ---- 线上帧：一条流一个请求 ----

type Request struct {
	V  int             `json:"v"`
	M  string          `json:"m"`
	ID uint64          `json:"id"`
	P  json.RawMessage `json:"p,omitempty"`
}

type ErrorResponse struct {
	OK   bool    `json:"ok"` // false
	Code ErrCode `json:"code"`
	Msg  string  `json:"msg"`
}

// 方法载荷（成功响应与 "ok":true 平铺）
type HelloParams struct {
	V     int      `json:"v"`
	Caps  []string `json:"caps,omitempty"`
	Token string   `json:"token,omitempty"`
}
type HelloResult struct {
	Node  NodeInfo `json:"node"`
	Scope string   `json:"scope"` // "all" 或 token 里的 scope
}
type ShareGetResult struct {
	Snapshot ShareSnapshot `json:"snapshot"`
}
type BlobOpenParams struct {
	Sha Hash  `json:"sha"`
	Off int64 `json:"off,omitempty"` // 默认 0
	N   int64 `json:"n,omitempty"`   // <=0 = 到末尾
}
type BlobOpenHeader struct {
	Sha  Hash  `json:"sha"`
	Size int64 `json:"size"`
	Off  int64 `json:"off"`
	N    int64 `json:"n"` // 实际字节数（=min(请求 n, Size-Off)）
}
type PingParams struct{}
type PingResult struct {
	T int64 `json:"t"` // 服务端 unixnano（客户端自己算 RTT）
}

// 帧 = 4 字节大端长度 + JSON（上限 1 MiB）
const MaxMsg = 1 << 20

func WriteMsg(w io.Writer, v any) error
func ReadMsg(r io.Reader, v any) error
```

### 实现方式

- `WriteMsg`：`json.Marshal` → 判长度 ≤ `MaxMsg` → 写 4 字节 BE 长度 → 写 JSON。
- `ReadMsg`：`io.ReadFull` 读 4 字节 → 判长度 → 读满 → `json.Unmarshal`。短读返回 `io.ErrUnexpectedEOF`。
- 成功响应**没有信封**：服务端直接写 `{"ok":true, ...方法字段}`；客户端先解到 `{OK bool; Code; Msg; Raw json.RawMessage}` 再 `json.Unmarshal(Raw, &result)`。
- `ValidHash` 用常量时间无关的简单逐字节检查即可（不是秘密比较）。

### 测试

金样 JSON 编解码表（含缺省 off/n）、长度越界、`ValidHash` 边界。

---

## 2. `blob`（L1）

### 职责

内容寻址存储（CAS）+ **唯一**索引表。`Put` 写入并算 sha，`Open` 支持任意 range，`Stat/Has`。不含合集概念、不含网络。

### 文件

```
blob/
  store.go     Open / Put / PutRef / Open / Stat / Has / Manifest / ManifestPage / Segments / OpenChunk / Close
  schema.sql   blob + file_manifest + file_chunk（含 ext_path / ext_mtime、chunk_sha 索引）
  index_sql.go SQLite 索引实现（单连接；短事务）
```

### API

```go
package blob

type Info struct {
	Sha     core.Hash
	Size    int64
	Name    string // 仅显示用，可空
	AddedAt int64  // unix 秒
	ExtPath string `json:"-"` // 非空：外部引用绝对路径
}
type Segment struct {
	FileSha  core.Hash
	Index    int
	Off      int64
	N        int64
	ChunkSha core.Hash
}

type Store struct{ /* root, blobs, tmp, idx */ }

func Open(root string) (*Store, error) // 建 root/{blobs,tmp} + root/blob.db + 建表
func (s *Store) Close() error

func (s *Store) Put(r io.Reader) (core.Hash, int64, error)        // copy 模式：1 MiB 分块写 CAS + manifest
func (s *Store) PutNamed(r io.Reader, name string) (core.Hash, int64, error)
func (s *Store) PutRef(filePath, name string) (core.Hash, int64, error) // ref 模式：零拷贝 + manifest
func (s *Store) Open(sha core.Hash, off, n int64) (io.ReadCloser, error) // 透明兼容 chunked/ref/legacy
func (s *Store) Stat(sha core.Hash) (Info, error)
func (s *Store) Has(sha core.Hash) bool
func (s *Store) Manifest(fileSha core.Hash) (core.FileManifest, error)
func (s *Store) ManifestPage(fileSha core.Hash, after, limit int) (core.ChunkManifestResult, error)
func (s *Store) Segments(chunkSha core.Hash) ([]Segment, error)
func (s *Store) OpenChunk(fileSha core.Hash, idx int) (core.Chunk, io.ReadCloser, error)
```

### 实现方式

**SQLite 表**（详见 `docs/spec/data-model.md`；单连接 `SetMaxOpenConns(1)`，`blob` 批量 upsert 与 `file_manifest` 写入都用短事务，绝不在写大文件时长期持锁）：

```sql
CREATE TABLE IF NOT EXISTS blob(
  sha TEXT PRIMARY KEY, size INTEGER NOT NULL, name TEXT NOT NULL DEFAULT '',
  added_at INTEGER NOT NULL, ext_path TEXT NOT NULL DEFAULT '', ext_mtime INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS file_manifest(
  file_sha TEXT PRIMARY KEY, size INTEGER NOT NULL, chunk_size INTEGER NOT NULL,
  chunk_count INTEGER NOT NULL, name TEXT NOT NULL DEFAULT '', added_at INTEGER NOT NULL,
  version INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS file_chunk(
  file_sha TEXT NOT NULL, idx INTEGER NOT NULL, off INTEGER NOT NULL, n INTEGER NOT NULL,
  chunk_sha TEXT NOT NULL, PRIMARY KEY(file_sha, idx)
);
CREATE INDEX IF NOT EXISTS file_chunk_sha ON file_chunk(chunk_sha);
```

**Put / PutNamed（copy 模式，分块）**：
1. 用 `io.ReadFull` 以 1 MiB 为单位流式切块，每块算 `chunk_sha` 并写 `blobs/<chunk_sha[:2]>/<chunk_sha>`（tmp→sync→rename，同内容已存在则去重）；同时更新完整文件 sha 与 `chunks`。
2. chunk 的 `blob` 行每 256 块一个短事务 `putBlobs`；最后写一条 file_sha 的 blob 行（清同内容旧外部引用，CAS 优先）并短事务 `putManifest`（upsert manifest + 删旧 `file_chunk` + 批量插入新行）。
3. 空文件：`chunk_count=0`，不写 chunk 文件，只写 manifest。

**PutRef 流程（外部引用，零拷贝 + manifest）**：
1. `filepath.Abs` + `filepath.EvalSymlinks` 得规范绝对路径；打开后确认普通文件。
2. 同一 fd 以 1 MiB 缓冲流式算完整 sha256 和每块 sha256；哈希前后核对 size/mtime，并确认路径仍指向同一文件。
3. 若同内容已经是 CAS/chunk manifest（manifest 存在且所有 chunk 文件落盘）则跳过外部引用登记（CAS 优先）；否则 `putRef`（`ON CONFLICT ... WHERE blob.ext_path <> ''`，已有 CAS 不覆盖，已有外部引用更新 ext_path/ext_mtime）并写 manifest。
4. `Open/Stat/Has/Manifest/ManifestPage/OpenChunk` 统一校验外部文件；未登记、缺失或 size/mtime 变化 → `NOT_FOUND`（HTTP 404），已坏的 ref 不回退 manifest。

**Open(sha, off, n)**：
1. `core.ValidHash(sha)` 不合法 → `core.ErrBadRequest`（**先验证再拼路径**，路径穿越第一道闸）。
2. 先走 `openWholeRange`：`resolvePath` 优先 CAS 整文件，缺失才回退 DB 中登记且绝对路径的 `ext_path`；`openResolved` 打开后用同一 fd 的 `f.Stat()` 校验普通文件与 ext 的 size/mtime。
3. 若整文件不存在：如果 `blob` 行 `ext_path != ""` 直接返错；否则查 `file_manifest`，由 `openManifestRange` 用 `chunksInRange` 找到覆盖 `[off, off+n)` 的 chunk 并透明拼装（chunk CAS 优先，ref 回退父文件 range）；无 manifest 的旧整文件直接返回原错误。
4. 越界 → `RANGE`；`n <= 0` → 到末尾；`off+n` 自动 clamp。`Stat` 对 chunked 文件从 manifest 取 size/name/addedAt；`Has` 走同一解析/校验逻辑。

**OpenChunk(fileSha, idx)**：先确认 manifest（无 manifest 时旧整文件虚拟为单 chunk）；验证外部引用未漂移后查 `file_chunk` 行；chunk CAS 命中直接切片读，否则回退父文件外部引用 range（同样 fd size/mtime 校验）；`idx` 越界 → `NOT_FOUND`。

**Manifest / ManifestPage / Segments**：`Manifest` 返回完整清单；`ManifestPage` 按 `after/limit` 分页（默认 256、最大 1024），空文件返回空列表；`Segments(chunkSha)` 通过 `file_chunk_sha` 反查 `{fileSha, idx, off, n}`。

**并发**：`Put` 可并发；同内容并发 Put 都成功（rename 覆盖幂等 + UPSERT）。**v1 不做 Delete / GC**。尚无正式部署，schema 直接最新列，不做旧库迁移。

### 测试

roundtrip（100 B / 1 MiB / 10 MiB）；去重；range 矩阵；非法 sha 无法触达磁盘；并发 Put 同内容；外部引用零拷贝/range/未登记不可访问/源文件修改或删除 404/CAS 优先；多 chunk manifest + 跨块 range + 分页 + `Segments` + ref 分块漂移 404 + 空文件 manifest。

---

## 3. `net`（L1）

### 职责

会话 + 多路流。信令（PeerJS 兼容 WS）、ICE/UDP 打洞、三种承载（`quic`/`hy2`/`classic`）、流复用、断网重连、多 peer 管理。**不含任何网盘语义**。

### 文件（从 p2ptun 剪，注明 copied-from `p2ptun@e4e516f`）

```
net/
  link.go        Config / Link / Dial / Accept / Start
  session.go     Session / Stream 实现（quic 与 classic 两种）
  peerjs.go      ← p2ptun peerjs.go（signalingClient / heartbeatLoop / sendLeave）
  ice.go         ← p2ptun native_udp.go（buildICEAgent / icyPacketConn / control channel 交换）
  transport_quic.go ← p2ptun quic_transport.go + native_udp.go 的 runNativeQUIC*（quicSecretALPN / generateQUIC*TLS）
  transport_hy2.go  ← p2ptun native_udp.go 的 runNativeHy2*（hy2Auth / hy2ConnFactory）
  mux.go         ← p2ptun bridge.go（transport / streamReg / 9 字节帧）
  netfix.go      ← p2ptun netfix.go（watchNetworkChanges / clearProxyEnv / 探针，按需删减）
```

### API

```go
package net

type Stream interface {
	io.ReadWriteCloser
	SetDeadline(t time.Time) error
	SetReadDeadline(t time.Time) error
	SetWriteDeadline(t time.Time) error
}

type Session interface {
	PeerID() string
	Proto() string     // "quic" | "hy2" | "classic"
	OfferMeta() string // 建立时对端带来的 OFFER metadata（identity 校验用）
	OpenStream(ctx context.Context) (Stream, error) // dialer 侧
	AcceptStream() (Stream, error)                  // listener 侧
	Close() error
	Done() <-chan struct{}
}

type Config struct {
	PeerID     string        // 信令 id；节点 = nodeID
	Secret     string        // 节点级 PSK；空 = 不校验
	Signal     string        // broker URL；空 = 只支持 Direct
	Proto      string        // "quic"(默认) | "hy2" | "classic"
	Bandwidth  int           // hy2 用的 Mbps；Proto!="hy2" 忽略
	ListenAddr string        // UDP 绑定，默认 ":0"
	DirectAddr string        // 对外宣告的 host:port，默认自动探测
	STUN       []string      // 默认公共 STUN 列表
	MaxPeers   int           // 默认 16
	Authorize  func(offerMeta string) error // 注入：identity.Gate.CheckOffer；nil 时退化为 Secret 比对
	OnEvent    func(Event)
	Logger     *slog.Logger
}

type Event struct {
	Type   string // "session.up" | "session.down"
	PeerID string
	Proto  string
	Err    string
}

type DialOptions struct {
	Signal  string        // 覆盖 Config.Signal
	Proto   string        // 覆盖 Config.Proto
	Secret  string        // 覆盖 Config.Secret
	Direct  string        // 非空 = 免信令直连 host:port（只支持 quic/hy2）
	Timeout time.Duration // 默认 20s
}

type Link struct{ /* ... */ }

func New(cfg Config) (*Link, error)
func (l *Link) Start(ctx context.Context) error // 起信令注册循环 + accept 循环
func (l *Link) Accept(ctx context.Context) (Session, error)
func (l *Link) Dial(ctx context.Context, peerID string, o DialOptions) (Session, error)
func (l *Link) Addr() string // 本端 direct host:port
func (l *Link) Close() error
```

### 实现方式

**会话建立（7 步，Dialer = D，Listener = L）**：

1. D 连信令：`ws(s)://<signal>/peerjs?key=peerjs&id=<本端PeerID>&token=<rand>`；等 `OPEN`。
2. D 发 `OFFER{dst: peerID, payload:{type:"data", connectionId:<rand>, metadata:"p2pd/1;proto=<p>;auth=<hex>"}}`。
   `auth = hex(HMAC-SHA256(secret, "p2pdrive/offer/v1"))[:32]`（secret 为空则不带 `auth=`）。
3. L 收到 OFFER：调 `Authorize(meta)`（`identity.CheckOffer`）；**失败 → 回 `LEAVE` 并丢弃，不建 WebRTC、不打洞**（反扫描，p2ptun 同款）。通过 → 建 WebRTC PeerConnection，回 `ANSWER`，双方经 WS 交换 `CANDIDATE`；D 在 `createOffer` 前 `CreateDataChannel("ctl")`（DataChannel 只能发起方建）。
4. `ctl` 打开后，双方在控制通道里交换 `{proto, ufrag, pwd, candidates?}`；**两端 proto 不一致 → 关会话报错**。
5. 各自 `pion/ice` `Agent` 用对方凭据起（host + srflx），打洞；`OnConnectionStateChange` 成功 → 切换。
6. 按 proto 起承载：
   - `quic`：`quic-go` 跑在 `icePacketConn`（`ReadFrom/WriteTo` 包 ICE conn）上；TLS 1.3 自签证书，`NextProtos = [quicSecretALPN(secret)]`（`"p2pd-" + hex(sha256(secret))[:16]`，空 secret 用固定串）；`InsecureSkipVerify:true` + ALPN 已验。
   - `hy2`：hysteria core v2 `udp://` server/client；`hy2Auth.Authenticate` 比对 secret；带宽 = `Bandwidth` Mbps（Brutal）。
   - `classic`：直接用 `ctl` 这条 DataChannel 当字节管，上 `bridge.go` 的 9 字节帧多路复用：`[type:1][streamID:4][len:4][payload]`，类型沿用 p2ptun `bridge.go`（OPEN/DATA/CLOSE/KEEPALIVE）。
7. `Session` 就绪：`OpenStream` 分配新 streamID（dialer 侧从 1 递增；classic 走 `streamReg.allocID`），QUIC 则 `conn.OpenStreamSync`；listener 侧 `AcceptStream` 从 channel 取。

**其它**：
- `classic` 每 15s 发 KEEPALIVE 帧；QUIC/hy2 用 idle timeout 30s + 心跳 ping。
- `MaxPeers`：信号量；满 → 新会话直接关并记 `session.down`。每 peer 独立 UDP 五元组（p2ptun exposeManager 的 key `peer + connID`）。
- 重连：`netfix.watchNetworkChanges` 指纹变 → `forceSignalingReconnect()`；已建会话自然断开（调用方靠 `Session.Done()` 感知）；信令断线用指数退避 1s→30s 重连。
- `net` 不碰磁盘；`Link` 关闭时关掉所有 session 与 WS。

### 测试

- 三承载合约测试（本机双 `Link`）：Dial → Accept → 打开 2 条流并发各收发 1 MiB → 校验；proto 不一致必拒。
- 错 secret：Dial 后 signaling 收到 `LEAVE`，无 ICE 流量。
- `session` 半关（Close 后 `Done()` 关闭）。
- 合约测试用 `-short` 跳 hy2（CI 慢时）。

### 3.7 可选承载（v2 候选，不在 MVP-0）：`kcp` —— KCP over 不可靠 DataChannel

**为什么**：浏览器只能走 WebRTC DataChannel，默认 reliable+ordered 的 SCTP 在丢包链路上有 1 s 最小 RTO 与队头阻塞（p2ptun architecture §1.2 实测 15–30 Mbps）。把 DataChannel 配成 `{ordered:false, maxRetransmits:0}`（类 UDP）再在上面跑 KCP（快速重传、可调 nodelay），是浏览器端唯一能拿到「低延迟重传」的路子。节点↔节点仍用 `quic`，**不要**用 KCP 替换 QUIC。

**接入点（零契约改动）**：新增 `net/transport_kcp.go`，注册为第 4 个 `net.Transport`：`Proto = "kcp"`。KCP 产出的是一条可靠有序字节流 → 仍套 9 字节帧复用（`mux.go`）→ `net.Session` 与 4 个 RPC 方法不变。

**4 步对接（classic 握手照旧，只换字节管）**：
1. 数据通道：`pc.createDataChannel("kcp", {ordered:false, maxRetransmits:0})` —— 我们的零依赖 SDK 直接调原生 `RTCPeerConnection`，**不经过 PeerJS 库**，所以没有 `peer.connect` / `serialization` 这些选项，也没有 PeerJS 版本差异的坑；建好后断言 `dc.ordered === false && dc.maxRetransmits === 0`。
2. KCP 实例：每会话 1 个（浏览器端 WASM 或纯 JS 移植；Go 侧用 `xtaci/kcp-go` 的 `NewKCP(conv, output)`）；`output` → `if dc.bufferedAmount < 256<<10 { dc.send(seg) }`（超了先不发，KCP 超时重传）；`dc.onmessage` → `ikcp_input`。
3. 时钟：`setInterval(10ms)` 跑 `ikcp_update(now)` + `ikcp_flush`，放 **Web Worker**（后台标签页主线程计时器会被降频到 1 s 甚至冻结）；`ikcp_recv` 出的字节喂给 9 字节 mux；主线程用 `dc.bufferedAmountLowThreshold` 恢复发送。
4. 参数：`ikcp_setmtu(1100)`（KCP 头 24 B 计入；给 SCTP→DTLS→UDP/IP 留余量，别用 1400）；`nodelay(1, 10, 2, 1)` 起步；窗口按实测调。

**已知坑**：
- 单 KCP 是一条有序流 → 复用在上面的多条 stream 之间仍有 HOL（大文件重传会卡住同会话的 `ping`）；接受就 1 实例，不接受就 per-stream KCP 实例（按 streamID 分流）。
- 不可靠 DataChannel 的 SCTP 仍有自己的拥塞控制与缓冲，实测前别假定 KCP nodelay 一定更快。
- Safari / 老浏览器的 `maxRetransmits:0` 需 feature-detect：建 channel 失败或 `dc.maxRetransmits !== 0` → 回退 `classic`。
- 外部资料里的 `serialization:'raw'` 不是 PeerJS 标准值（标准是 `'binary' | 'binary-utf8' | 'json' | 'none'`）；我们不用 PeerJS 库，无此问题。

**转正判据（先 spike 实测再决定）**：1% / 3% 丢包、50 ms RTT 下对比 `classic`（reliable DC）与 `kcp` 的 100 MiB 吞吐与 p95 延迟；`kcp` 吞吐 ≥ 2× 且 p95 不劣才转正。转正后：`hello.caps` 加 `"transport:kcp"`，浏览器默认先试 `kcp` 回落 `classic`，CLI 用 `--proto kcp`。

---

## 4. `identity`（L1）

### 职责

节点身份、准入、分享令牌、邀请 URI。无状态（除 key 文件）。

### 文件

```
identity/
  key.go     LoadOrCreateKey / NodeID / Sign
  gate.go    Gate: CheckOffer / AdmitHello
  token.go   IssueToken / VerifyToken（HMAC）
  invite.go  Invite / ParseInvite / String
```

### API

```go
package identity

type Key struct{ /* ed25519.PrivateKey */ }

func LoadOrCreateKey(path string) (*Key, error) // 权限 0600；文件 = 32 字节 seed（hex）
func (k *Key) NodeID() string                   // hex(sha256(pub))[:32]
func (k *Key) Public() ed25519.PublicKey
func (k *Key) Sign(msg []byte) []byte

type Policy struct {
	Secret string // 节点级 PSK；"" = 只认 token
	Open   bool   // true = 允许无 token 的只读会话？v1 恒 false（要公开共享就发一个不收口令的 token）
}

type Caller struct {
	Scope  string // "all" 或 token 里的 scope 字符串
	ViaPSK bool
}

type Gate struct{ /* key, policy */ }

func NewGate(key *Key, p Policy) *Gate

// 给 net.Config.Authorize 用：meta = OFFER.metadata 原串
// 语法：p2pd/1;proto=<p>;auth=<hex>
// 有 auth → 必须等于 hex(HMAC-SHA256(secret,"p2pdrive/offer/v1"))[:32]；没有 auth → 放行到 hello 再判
func (g *Gate) CheckOffer(meta string) error

// 会话 hello 时调用：token 非空 → 验 token；token 空 → 必须 OFFER 带了合法 auth（PSK 会话）
func (g *Gate) AdmitHello(offerMeta, token string) (Caller, error)

// share token：v1.<base64url(payload)>.<base64url(mac[:16])>
// payload = {"s":"<scope>","e":<exp unix，0=永不过期>}
// mac = HMAC-SHA256(nodeKey, "p2pdrive/token/v1\n"+payloadJSON)
func (g *Gate) IssueToken(scope string, ttl time.Duration) (string, error)
func (g *Gate) VerifyToken(tok string) (Caller, error)

type Invite struct {
	NodeID string // 32 hex
	Signal string // 可选
	Token  string // 可选
	Direct string // host:port，可选
}

func (i Invite) String() string                 // p2pdrive://<nodeID>?s=...&t=...&d=...
func ParseInvite(uri string) (Invite, error)    // 校验 scheme / nodeID 格式 / 字段 URL 解码
```

### 实现方式

- `NodeID` = `hex.EncodeToString(sha256.Sum256(pub))[:32]`（128 bit 指纹，URI 短）；key 文件 `hex(seed)\n`。
- `IssueToken`：payload 是 `{"e":exp,"s":scope}` 的紧凑 JSON（**字段顺序固定**，`s` 在前 `e` 在后 → 字节确定）；`mac` 取前 16 字节；`VerifyToken`：拆三段 → 重算 MAC → `hmac.Equal` → 解析 → `e != 0 && e < now` → `UNAUTHORIZED`。任一格式错 → `UNAUTHORIZED`（不区分原因）。
- `CheckOffer` 解析 `;` 分隔 `k=v`；`auth` 存在时 Hmac 常量时间比较；`secret==""` 而 meta 带 `auth` → 拒。
- `AdmitHello`：`token != ""` → `VerifyToken`；否则 `CheckOffer(offerMeta)` 必须带过 auth（`strings.Contains(meta,"auth=")` 且已验）→ `Caller{Scope:"all",ViaPSK:true}`；否则 `UNAUTHORIZED`。
- `Invite.String()` 用 `url.Values` 编码 query（`s`、`t`、`d`），`ParseInvite` 校验 `u.Scheme == "p2pdrive"`、`len(u.Host) == 32` 且 hex。

### 测试

token：正常/改 payload 一位/改 mac/过期/缺段；invite roundtrip 与脏输入；CheckOffer 各分支（无 auth 放行、错 auth 拒、空 secret + auth 拒）。

---

## 5. `library`（L2）

### 职责

合集（Collection）与共享范围的持久化；把 scope 解析成带版本号的 `ShareSnapshot`；路径安全。**不管字节、不管传输**。

### 文件

```
library/
  library.go   Open / PutCollection / GetCollection / ListCollections / DeleteCollection / AddEntry
  share.go     SnapshotFor / Allows
  path.go      ValidName / ValidEntryPath / SafeDest
```

### API

```go
package library

type Library struct{ /* dir */ }

func Open(dir string) (*Library, error) // dir=存储根；内部用 <dir>/collections

// ---- 合集 ----
func (l *Library) PutCollection(c core.Collection) error      // 全量替换；路径/重复/sha 校验；entries 按 Path 排序
func (l *Library) AddEntry(collection string, e core.Entry) (core.Collection, error) // 不存在则建
func (l *Library) GetCollection(name string) (core.Collection, error)
func (l *Library) ListCollections() ([]core.Collection, error) // 按 Name 排序
func (l *Library) DeleteCollection(name string) error

// ---- 共享快照（只按调用方 scope 生成，不落盘默认 roots） ----
func (l *Library) SnapshotFor(scope string) (core.ShareSnapshot, error) // ""|"all" = 全量；"col[/prefix]" = 过滤后
func (l *Library) Allows(scope string, sha core.Hash) bool // SnapshotFor 里是否含该 sha

// ---- 路径安全 ----
func ValidName(name string) bool
func ValidEntryPath(p string) error
func SafeDest(outDir, entryPath string) (string, error)
```

### 实现方式

- **存储**：`<dir>/collections/<name>.json`（`core.Collection` 的 JSON，格式化输出）；写：`<name>.json.tmp` → `os.Rename`。**不做内存缓存**：每次调用读盘（文件很小），多进程读写安全。
- `ValidName`：`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`。
- `ValidEntryPath(p)`：非空、≤1024；不能首尾 `/` 或含 `//`；按 `/` 分段，每段非空、非 `.`/`..`、不含 `< > : " | ? * \` 与控制字符、不以空格/点结尾、不是 Windows 保留名（`CON PRN AUX NUL COM1-9 LPT1-9`，忽略大小写、带扩展名也算）、不是 8.3 短名形态（`~` 结尾段）。
- `SafeDest(outDir, p)`：先 `ValidEntryPath(p)`；`dst := filepath.Join(outDir, filepath.FromSlash(p))`；`filepath.Rel(outDir, dst)` 不得以 `..` 开头；`os.Lstat(dst)` 若为 symlink → 拒。
- **SnapshotFor(scope)**：
  - `scope` ∈ {"", "all"} → 全部合集；否则 `scope = "col"` 或 `"col/prefix"`：只取该合集；有 prefix 时只留 `Path == prefix || strings.HasPrefix(Path, prefix+"/")` 的 entries。
  - `Version`：把过滤后的 `[]Collection`（已按 Name、Path 排序）序列化，`hex(sha256("scope="+scope+"\n"+json))[:16]`。
  - 空合集不出现在 snapshot；返回 `[]` 非 nil。
- `Allows`：`snap, err := SnapshotFor(scope)` → 遍历 entries 看 sha。

### 测试

- 表驱动 `ValidEntryPath`（50+ 例：`../x`、`/abs`、`a\\b`、`C:evil`、`con.txt`、`x `、`a./b`）。
- scope 过滤（prefix 边界：`dir` 不应命中 `dir2`）。
- version 稳定性：同一内容两次相等；改任一 entry 则变。
- 并发写合集（两个 goroutine `AddEntry`）——v1 用简单文件锁 `flock`（`syscall.Flock` unix / `LockFileEx` windows，封装成 `withLock(dir, fn)`）保护 read-modify-write。

---

## 6. `transfer`（L2）

### 职责

把 `Entry` 的字节从某个 `Source` 搬到本地目标文件：`.part` 续传、整文件 sha 校验、原子改名、进度/取消。**不管从哪拿（Source）、不管协议（PeerStreamer 接口）**。

### 文件

```
transfer/
  manager.go   Manager / Save / List / Get / Cancel / Wait（优先 tryChunkSave，回退 saveOne）
  source.go    Source / LocalSource / PeerSource / FindEntry
  save.go      saveOne：续传 / 拷贝 / 校验 / rename
  chunked.go   ChunkSource / ChunkProvider / ChunkTask / ChunkFetcher（并发分块 + .part.state 位图续传）
  chunk_save.go tryChunkSave：按 provider 取 manifest，失败自动回退 saveOne
```

### API

```go
package transfer

type PeerStreamer interface { // rpc.Client 实现；由消费方声明，transfer 不 import rpc
	BlobOpen(ctx context.Context, sha core.Hash, off, n int64) (io.ReadCloser, error)
}

type Source interface {
	Name() string
	Open(ctx context.Context, sha core.Hash, off int64) (io.ReadCloser, error)
}

type LocalSource struct{ Store interface{ Open(core.Hash, int64, int64) (io.ReadCloser, error) } }
type PeerSource struct{ Client PeerStreamer }

type Job struct {
	ID        string    `json:"id"`
	Path      string    `json:"path"` // "collection/entrypath"
	Sha       core.Hash `json:"sha"`
	Size      int64     `json:"size"`
	Done      int64     `json:"done"`
	State     string    `json:"state"` // queued | running | done | failed | canceled
	Err       string    `json:"err,omitempty"`
	Dst       string    `json:"dst"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type Event struct {
	Type string `json:"type"` // transfer.start | transfer.progress | transfer.done | transfer.failed | transfer.canceled
	Job  Job    `json:"job"`
}

type Options struct {
	Sources []Source      // 按优先级尝试；v1 = [LocalSource, PeerSource]
	MaxJobs int           // 默认 2
	OnEvent func(Event)   // 可选（api 接到 SSE）
	Buffer  int           // 默认 256 KiB
	ChunkProviders []ChunkProvider // 可选；对端声明 chunk.v1 时优先并发分块
	ChunkConcurrency int           // 默认由 ChunkFetcher 4
	ChunkMaxAttempts int           // 默认由 ChunkFetcher 3
}

type Manager struct{ /* ... */ }

func NewManager(opts Options) *Manager
func (m *Manager) Save(ctx context.Context, jobPath string, entry core.Entry, dst string) (id string, err error)
func (m *Manager) List() []Job
func (m *Manager) Get(id string) (Job, bool)
func (m *Manager) Cancel(id string) error
func (m *Manager) Wait(ctx context.Context, id string) (Job, error) // CLI 等任务结束

func FindEntry(snap core.ShareSnapshot, path string) (core.Entry, error) // path = "collection/entrypath"

// ---- MVP-1 分块下载（多源调度的接口预留；策略不在本仓） ----

type ChunkSource interface {
	OpenChunk(ctx context.Context, fileSha core.Hash, idx int) (io.ReadCloser, error)
}
type ChunkProvider interface {
	ChunkSource
	FetchManifest(ctx context.Context, fileSha core.Hash) (core.FileManifest, error)
}
// rpc.Client 与 cmd/p2pdrive 的 peerRegistry 均满足 ChunkProvider；
// Manager.run 先 tryChunkSave：provider 返回 manifest 且 sha/size 匹配则用 ChunkFetcher，
// 全部 provider 不可用（如 UNSUPPORTED/旧节点）才回退 saveOne/Source。
type ChunkTask struct {
	Dst         string
	Manifest    core.FileManifest
	Concurrency int           // 默认 4
	MaxAttempts int           // 默认 3
	Buffer      int           // 默认 256 KiB
	RetryDelay  time.Duration // 默认 50ms；<0 不等待
	OnProgress  func(done, total int64)
}
type ChunkFetcher struct{ Source ChunkSource }

func (f *ChunkFetcher) Fetch(ctx context.Context, task ChunkTask) error
```

### 实现方式（`saveOne` 状态机）

```
queued → running → done
                 ├→ failed   （保留 .part 可重试；sha/size 不符则删 .part）
                 └→ canceled （保留 .part）
```

1. `os.MkdirAll(filepath.Dir(dst), 0o755)`；`part := dst + ".part"`。
2. **续传定位**：`os.Stat(part)` → `done = size`；`done > entry.Size` → `os.Truncate(part, 0)` 且 `done = 0`；`done == entry.Size` → 直接跳到第 5 步校验。
3. 逐个 `Source` 试：`rc, err := src.Open(ctx, entry.Sha, done)` 成功一个就 break（都失败 → failed）。
4. 拷贝：`f, _ := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o644); f.Truncate(done); f.Seek(done, 0)`；`io.CopyBuffer(f, progressReader{rc, &done}, buf)`；每 200 ms（时间节流）发一次 `transfer.progress`。`ctx.Done()` → canceled。
5. **校验**：`f.Sync(); f.Close()`；重开 `part` 从头算 sha256（`io.Copy(h, f)`）并比对 `entry.Sha` 与 size；不符 → `os.Remove(part)`，failed（`Err=sha mismatch`）。
6. `os.Rename(part, dst)`（Windows/POSIX 都覆盖旧 dst）→ done。
7. `Save` 同步创建 job（`randHex(4)` 作 ID）并起 goroutine；`Wait` 轮询/等 channel。

**一致性取舍**：顺序续传后重算整文件 sha（多读一遍盘，换来零状态）；`ChunkFetcher` 用 `.part.state` 位图 + 最终整文件 sha 双保险。

**ChunkFetcher 状态机（`transfer/chunked.go`）**：
1. **校验 manifest**：`FileSha`/`ChunkSha` 合法，chunk 连续覆盖 `[0, size)`，空文件必须 `chunkCount==0 && len(chunks)==0`。
2. **空文件显式分支**：直接创建 0 字节 `.part` → sync/close → 原子 rename；删除旧 `.part.state`。
3. **续传**：读 `.part.state`（`{fileSha,size,chunkSize,chunkCount,bitmap}`）；状态缺失/元数据不匹配/`.part` 大小不等于 `size` → 删除 state，截断清空 `.part` 重来（绝不信任 `.part` 文件大小）；有效则按位图跳过已完成 chunk。状态更新走“写临时文件 → sync → 原子 rename”。
4. **并发拉取**：默认 4 worker，每 chunk 最多 `MaxAttempts` 次；每次 `Source.OpenChunk(ctx,fileSha,idx)` 后用 `io.LimitReader(rc, chunk.N+1)` 卡死读取上限；长度必须恰好 `N`、sha256 必须等于 `chunk.Sha`（不匹配/长度不符可重试到上限）；`NOT_FOUND`/`UNAUTHORIZED`/`BAD_REQUEST`/`RANGE`/`UNSUPPORTED` 立即失败不重试；成功后 `WriteAt` 落盘、置位图、上报进度。
5. **收尾**：Sync/Close 后重算整文件 sha256 与 size；不符则删 `.part` 与 `.part.state` 并报错；一致则原子 rename 到 `Dst`，删除 `.part.state`，上报最终进度。取消时保留 `.part` 与已持久化位图。

### 测试（fake Source 足够，不需要真网络）

- 正常 1 MiB；预置半截 `.part` → 只收剩余字节且 sha 一致；`.part` 比 Size 大 → 重置；源返回错字节 → failed 且 `.part` 被删；`Cancel` → canceled 且 `.part` 保留；`FindEntry` 命中与缺失。
- ChunkFetcher：位图续传跳过已完成 chunk；无 state 时不信任 `.part` 大小；可重试错误重试到成功；NOT_FOUND 不重试；哈希不匹配重试到上限；无限流被 LimitReader 卡住；空文件显式 0 字节分支；整文件哈希不符清理 `.part`/state；非法 manifest 拒绝。

---

## 7. `rpc`（L2）

### 职责

drive 协议（4 个方法）的服务端与客户端。**一条流一个请求**；鉴定 caller；把 `net.Session` 的流映射到 `library`/`blob`。

### 文件

```
rpc/
  server.go    Server / ServeSession / handleStream / 方法分发（核心 4 + x.chunk.*）
  client.go    Client / Dial / ShareGet / BlobOpen / Ping / ChunkManifest / FetchManifest / OpenChunk / HasCap
```

### API

```go
package rpc

type Store interface {
	Stat(sha core.Hash) (StoreInfo, error)
	Open(sha core.Hash, off, n int64) (io.ReadCloser, error)
}
// 可选：store 实现它时 NewServer 自动在 caps 追加 core.ChunkCaps
type ChunkStore interface {
	ManifestPage(fileSha core.Hash, after, limit int) (core.ChunkManifestResult, error)
	OpenChunk(fileSha core.Hash, idx int) (core.Chunk, io.ReadCloser, error)
}

type Deps struct {
	NodeID string
	Proto  string
	Caps   []string // 默认 ["sha256","range"]；Store 实现 ChunkStore 时追加 "chunk.v1"
	Store  Store    // 生产为 *blob.Store（经 cmd 的 rpcStore 适配）
	Lib    Library
	Gate   Gate
	Logger *slog.Logger
}

type Server struct{ /* ... */ }
func NewServer(d Deps) *Server
func (s *Server) ServeSession(ctx context.Context, sess net.Session) error
// 循环 sess.AcceptStream() → 每条流 go handleStream(ctx, sess, st)

type ClientOptions struct {
	Token string
	Caps  []string // 默认 ["range","chunk.v1"]
}

type Client struct{ /* ... */ }
func Dial(ctx context.Context, sess net.Session, o ClientOptions) (*Client, error) // 立刻跑 hello
func (c *Client) Node() core.NodeInfo
func (c *Client) Scope() string
func (c *Client) HasCap(name string) bool
func (c *Client) ShareGet(ctx context.Context) (core.ShareSnapshot, error)
func (c *Client) BlobOpen(ctx context.Context, sha core.Hash, off, n int64) (io.ReadCloser, error)
func (c *Client) ChunkManifest(ctx context.Context, fileSha core.Hash, after, limit int) (core.ChunkManifestResult, error)
func (c *Client) FetchManifest(ctx context.Context, fileSha core.Hash) (core.FileManifest, error)
func (c *Client) OpenChunk(ctx context.Context, fileSha core.Hash, idx int) (io.ReadCloser, error) // 满足 transfer.ChunkSource
func (c *Client) Ping(ctx context.Context) (time.Duration, error)
func (c *Client) Close() error
```

### 线上时序（服务端 `handleStream`）

1. `core.ReadMsg(st, &req)`；非法 JSON / `req.V != 1` → 回 `UNSUPPORTED`，关流。
2. 每会话一个 `state{mu, helloDone bool, caller identity.Caller}`：
   - `req.M != "hello"` 且未 hello → `UNAUTHORIZED`。
   - `hello`：`gate.AdmitHello(sess.OfferMeta(), p.Token)` → 存 `caller`；回 `{ok:true,node:{nodeId,proto,caps},scope}`。重复 hello → `BAD_REQUEST`。
3. 分发：
   - `share.get` → `lib.SnapshotFor(caller.Scope)` → `{ok:true,snapshot}`。
   - `blob.open` → `params{sha,off,n}`：
     a. `lib.Allows(caller.Scope, sha)` 否 → `NOT_FOUND`（不暴露"存在但无权"）；
     b. `info, err := Store.Stat(sha)`；`off<0||off>info.Size` → `RANGE`；
     c. `n2 := n<=0 ? size-off : min(n, size-off)`；
     d. 写 `{ok:true,"sha":...,"size":...,"off":...,"n":n2}`（`core.BlobOpenHeader` 平铺 `ok`）；`io.CopyN(st, rc, n2)`；关流。中段错 → 直接关流（客户端按"读不满 n 字节"判失败）。
   - `ping` → `{ok:true,"t":time.Now().UnixNano()}`。
   - `x.chunk.manifest` → 解析 `ChunkManifestParams`；Store 不实现 `ChunkStore` → `UNSUPPORTED`；`lib.Allows(caller.Scope, fileSha)` 否 → `NOT_FOUND`；`Store.ManifestPage` → 平铺 `ChunkManifestResult`（空 chunks 归一为 `[]`）。
   - `x.chunk.open` → 同样鉴权后 `Store.OpenChunk(fileSha, idx)`；写 header `ChunkOpenHeader` 后 `io.CopyN(st, rc, ch.N)`；错误映射与 `blob.open` 一致。
   - 其它 `m`（含未注册的 `x.*`）→ `UNSUPPORTED`。
4. 写响应统一 helper：成功 `{"ok":true,"<字段>":...}`；失败 `core.ErrorResponse`。

### 客户端实现

- 每次调用：`st, _ := sess.OpenStream(ctx)` → `core.WriteMsg(st, core.Request{V:1,M:...,ID:seq,P:raw})` → `core.ReadMsg(st, &env{OK, Code, Msg, Raw})` → 失败返回 `&core.Error{Code, Msg}`；成功 `json.Unmarshal(Raw, &out)`。
- `BlobOpen`：读 header（`BlobOpenHeader`）→ 返回 `&blobStream{st, remain: hdr.N}`：`Read` 只读 `remain` 字节，`Close` 关流（即取消）。
- `Dial`：串行先 `hello`；失败关 session。`Ping`：记 `t0 := time.Now()` → `ping` → `time.Since(t0)`（服务端只回自己时钟，不发 t0）。

### 测试

用 `net.Pipe` 做内存 `Stream` + fake `Session`：可单元测试全部方法（**这正是 milestone A 的"内存 Stream 假传输"**）。覆盖：hello 前调其它方法、错 token、越权 sha（NOT_FOUND）、range 边界、服务端断开时客户端读错误的语义；分块：`chunk.v1` caps 自动追加、旧 fakeStore 保持两 caps、manifest 分页拼装、OpenChunk 字节、按 `(fileSha, idx)` 的 scope 隔离、旧节点返回 `UNSUPPORTED`。

---

## 8. `api`（L3）

### 职责

本机唯一管理面：HTTP JSON + SSE。**没有 WS admin 动词**。

### 文件

```
api/
  server.go   Server / New / Handler / Serve / 鉴权中间件
  routes.go   各 handler
  events.go   in-proc Hub（SSE 广播）
  static.go   /console 旧路径重定向到 /
  web.go      / 管理台静态托管、/__web/* 会话与登录接口
```

实现与完整说明见 [`api/README.md`](../../api/README.md)、[`docs/web-console.md`](../web-console.md)。

### API（HTTP）

约定：请求/响应 JSON；错误 `{"error":{"code":"BAD_REQUEST","msg":"..."}}`（HTTP 4xx/5xx 对应）；鉴权：`Token != ""` 时需 `Authorization: Bearer <t>`（SSE 可用 `?token=`）；`Token == ""` 时只允许回环来源。

| 方法 | 路径 | 请求 | 响应 |
|---|---|---|---|
| GET | `/api/node` | — | `{nodeId, proto, caps, signal, directAddr, secretSet:bool, invite:"p2pdrive://..."}` |
| POST | `/api/ingest?collection=&path=` | 原始 body（流式） | `{sha,size}`（给了 collection 则同时 `AddEntry`） |
| POST | `/api/ingest` | `{localPath, collection?, path?}` | `{sha,size}` |
| GET | `/api/collections` | — | `{collections:[{name, entries, updatedAt}]}` |
| GET | `/api/collections/{name}/download?path=` | — | 条目字节流（`Content-Disposition: attachment`；支持 `HEAD` 与单段 `Range`；只读） |
| PUT | `/api/collections/{name}` | `{entries:[{path,sha,size}]}` | `{collection}` |
| DELETE | `/api/collections/{name}` | — | 204 |
| POST | `/api/share/token` | `{scope, ttlSec}` | `{token, uri}` |
| GET | `/api/transfers` | — | `{jobs:[Job]}` |
| GET | `/api/transfers/{id}/download` | — | 已完成任务的 `dst` 文件流（attachment；支持 `HEAD` 与单段 `Range`；只读） |
| POST | `/api/transfers` | `{uri, path, out}` | `{id}` |
| DELETE | `/api/transfers/{id}` | — | 204 |
| GET | `/api/events` | — | `text/event-stream`：`data: {"type":"transfer.progress","job":{...}}\n\n` |
| GET | `/` | — | 管理台静态页面（`ConsoleFS` 内嵌资源或测试用 `ConsoleDir` 非空时；源码见 [`web/console/index.html`](../../web/console/index.html)） |
| GET | `/__web/session` | — | `{protected, authenticated}` |
| POST | `/__web/login` | `{token}` | 校验 admin token 并下发 `pd_admin` cookie（支持 `/#token=` fragment 登录） |
| POST | `/__web/logout` | — | 清除 `pd_admin` cookie |
| GET | `/console/*` | — | 旧路径保留兼容，鉴权后 301 重定向到 `/` |

Go 侧：

```go
package api

type Deps struct {
	Key      *identity.Key
	Gate     *identity.Gate
	Store    *blob.Store
	Lib      *library.Library
	Transfer *transfer.Manager
	NodeInfo func() (proto, signal, directAddr string; caps []string)
	Token    string // adminToken；空 = 只许回环
	ConsoleFS  fs.FS // 内嵌 web/console 资源；优先于 ConsoleDir
	ConsoleDir string // 可选磁盘回退（测试/本地定制）
	Logger   *slog.Logger
}

type Server struct{ /* ... */ }
func New(d Deps) *Server
func (s *Server) Handler() http.Handler
func (s *Server) Serve(ctx context.Context) error // 默认 Addr "127.0.0.1:7460"，ctx.Done() 优雅关
```

### 实现方式

- `mj := http.NewServeMux()`；Go 1.22+ 路由模式 `POST /api/collections/{name}`。
- 鉴权中间件：`if Token != ""` → 比较 Bearer/`?token=`（`subtle.ConstantTimeCompare`）；否则 `ip.IsLoopback(RemoteAddr)` 才放行，否则 403。
- `POST /api/transfers`：`identity.ParseInvite(uri)` → `net.New` + `link.Dial` → `rpc.Dial(token)` → `ShareGet` → `transfer.FindEntry(snap, path)` → `dst := library.SafeDest(out, entry.Path)` → `Transfer.Save(...)`；会话在任务结束后关（由任务 goroutine `defer`）。
- SSE hub：`map[chan []byte]struct{}` + 互斥锁；`Publish(v any)` 序列化后非阻塞投递（满则丢最旧/跳过）；handler 设 `Content-Type: text/event-stream`、`flusher.Flush()`、25s 注释心跳 `: ping\n\n`。
- `transfer.Options.OnEvent = hub.Publish`（在 cmd 组装时接上）。
- 路径/参数校验错误一律转 `core.Error` → `httpStatus(code)` 映射表（`BAD_REQUEST→400, UNAUTHORIZED→401, NOT_FOUND→404, RANGE→416, UNSUPPORTED→422, INTERNAL→500`）。

### 测试

`httptest`：ingest→collections→share→token 的流程；鉴权（无 token 非回环 403；带 token 200）；SSE 收到一条 progress；管理台 `/` 静态托管与 `/__web/login` cookie 登录流程（见 [`api/web_test.go`](../../api/web_test.go)）。

---

## 9. `web`（L3）

### 职责

浏览器侧全部代码：零依赖 SDK（消费端）、单文件 `panel.html`、运营者 `console`（只打 `api`）。

### 文件

```
web/sdk/index.js     connect(uri, opts) → Client
web/sdk/invite.js    parseInvite(uri)
web/sdk/signal.js    PeerJS-WS 子集（OPEN/OFFER/ANSWER/CANDIDATE/HEARTBEAT）
web/sdk/rtc.js       establish() → RTCPeerConnection + DataChannel("drive")
web/sdk/mux.js       9 字节帧多路复用（与 net/mux.go 同格式）
web/sdk/rpc.js       核心 4 方法 + x.chunk.manifest / x.chunk.open 客户端
web/sdk/sha256.js    增量 SHA-256（取自 peerdrive-client 的纯 JS 实现）
web/sdk/save.js      showSaveFilePicker 流式写盘 / 内存 Blob 回退
web/panel/panel.html 单文件消费端（build.mjs 把 sdk 内联成 <script>）
web/console/{index.html,console.js,console.css}  四屏管理台：合集 / 分享 / 传输 / 节点（原生 ESM，挂在 /，见 ../../docs/web-console.md）
```

管理台与 API 共用同一个 `--api` 监听地址：`/` 为管理台，`/api/*` 为 API；登录与 `#token` 用法见 [`docs/web-console.md`](../web-console.md)。

### API（JS）

```js
import { connect } from './sdk/index.js'

const client = await connect('p2pdrive://<nodeID>?s=...&t=...', {
  onProgress: (p) => {}, // {phase:'connect'|'hello'|'share'|'download', ...}
})
client.node              // { nodeId, proto, caps }
client.hasCap('chunk.v1') // true 时 open(off=0) / save 走分块；旧节点自动回退 blob.open
await client.share()     // Promise<ShareSnapshot>
await client.open('col/dir/f.bin', { off: 0 } = {}) // Promise<ReadableStream<Uint8Array>>
await client.save('col/dir/f.bin', { name: 'f.bin', onProgress } = {})
                         // Promise<{ bytes: number, shaOk: true }>；sha 不符时 reject
client.close()
```

### 实现方式

- **信令**：`new WebSocket(signal)`（`wss://<host>/peerjs?key=peerjs&id=<rand8>&token=<rand>`）→ 发/收类型同 `net/peerjs.go`；浏览器是 **offerer**（DataChannel 只能 offerer 建）：`pc.createDataChannel('ctl', {ordered:true})` → `createOffer` → `setLocalDescription` → 发 `OFFER{dst: nodeID, payload:{type:'data', connectionId, label:'ctl', metadata:'p2pd/1;proto=classic', ...}}`；收 `ANSWER` → `setRemoteDescription`；`CANDIDATE` 双向转发；DC open 后先做 classic 握手（浏览器发 `{"type":"init","proto":"classic"}`，等节点回同形 init），再交给 mux；ICE 失败/15 s 超时 → reject（`ERR_CONNECT`）。
- **mux.js**：`DataChannel` 上 `arrayBuffer` 按 9 字节头拆帧 `[type:1][streamID:4][len:4]`；客户端分配 `streamID`（从 1 起）；`openStream()` 发 OPEN 帧返回 `{write(Uint8Array), read():Promise<chunk>, close()}`。
- **rpc.js**：与 `core` 同构——每请求开一条流，写 `TextEncoder` 的 JSON（前缀 4 字节内嵌在 mux payload 里，即 `WriteMsg` 同格式）→ 读响应 `{ok, ...}`；`blob.open` / `x.chunk.open` 读完 header 后 `remain` 字节走 `reader`。`caps` 默认 `['sha256','range','chunk.v1']`；`chunkManifest` / `fetchChunkManifest`（分页 + 元数据/索引/总大小校验）/ `openChunk`（header 校验）。
- **chunk 读取（index.js）**：`hasCap('chunk.v1')` 且 `off=0` 时 `fetchChunkManifest` → `ChunkBodyReader` 逐块 `openChunk`，校验 `header.sha/size` 对齐 manifest、读完每块校验 chunk sha256；任一块不符 `ERR_SHA_MISMATCH`。`off>0` 或旧节点走 `blob.open`；`x.chunk.manifest` 返回 `UNSUPPORTED` 也回退 `blob.open`。进度事件带 `mode:'chunk'|'blob'`、`chunkCount`、`chunkSize`。
- **save.js**：
  - 有 `window.showSaveFilePicker`：`fh = await showSaveFilePicker({suggestedName})` → `w = await fh.createWritable()` → 循环 `reader.read()` → `w.write(chunk)` + `sha.update(chunk)` + `onProgress({done, total})` → `await w.close()` → 校验 `sha.hex() === entry.sha`（不符 → reject）。
  - 无：累积 `Blob` → 校验 → `URL.createObjectURL` + `<a download>` 点击。
- **panel.html**：`#u=<urlencoded invite>` 或输入框粘贴；展示 `share()` 树（合集 → entries）；点击调 `save()`；顶部状态条（nodeId、proto、进度）。单文件、无外链依赖。
- **console**：四屏（合集增删/上传 = `/api/collections` + `/api/ingest`；发 token = `/api/share/token`；传输 = `/api/transfers` + SSE `/api/events`；节点 = `/api/node`），原生 ESM + `fetch`，同源部署（由 `api` 静态托管），不做构建链以外的框架。

### 测试

`node --test`（不经浏览器）：sha256 向量、invite 解析、mux 拆帧/组帧（对拍 Go 侧同格式）、rpc `x.chunk.*`、client 端到端（chunk.v1 分块下载/校验/篡改拒绝/UNSUPPORTED 回退）、`panel.html` 内联 SDK 逐字节一致性；e2e 由 `scripts/e2e.sh` 起真实浏览器（Playwright）跑 BrowserSave。

---

## 10. `cmd/p2pdrive`（L3）

### 职责

唯一二进制入口：解析命令 → 组装依赖（wiring）→ 跑。

### 文件

```
cmd/p2pdrive/
  main.go     子命令分发
  serve.go    serve：组装 + 启动顺序
  cli.go      ingest / token / id
  chunk.go    manifest / segments（本地分块查询）
  remote.go   ls / pull（dial 远端：net.Link → rpc.Client → transfer）
```

### CLI

```
p2pdrive serve  [--storage DIR] [--api 127.0.0.1:7460] [--signal URL] [--proto quic|hy2|classic]
                [--bandwidth N] [--listen :0] [--max-peers 16] [--secret S] [--admin-token T]
                [--stun host:port,...]
# --api 同时托管本地 API (/api/*) 与管理台 (/)，见 docs/web-console.md
p2pdrive id     [--storage DIR]                             # 打印 nodeID + invite
p2pdrive ingest <file> --storage DIR --collection NAME [--path PATH] [--copy]  # 默认外部引用零拷贝；--copy 分块复制进 CAS
p2pdrive token  --storage DIR --scope colA [--ttl 24h] [--signal URL]  # 打印 token + invite uri
p2pdrive manifest <file_sha> [--json] [--storage DIR]   # 打印分块清单
p2pdrive segments <chunk_sha> [--storage DIR]           # 查 chunk 出现在哪些文件片段
p2pdrive ls     <invite-uri> [--json]
p2pdrive pull   <invite-uri> <collection/entrypath> --out DIR [--proto quic] [--signal URL]
```

### 实现方式

**`serve` 启动顺序**：

```go
cfg := parseFlags()
key, _ := identity.LoadOrCreateKey(filepath.Join(storage, "node.key"))
gate := identity.NewGate(key, identity.Policy{Secret: secret})
store, _ := blob.Open(storage)
lib, _ := library.Open(storage)
link, _ := net.New(net.Config{PeerID: key.NodeID(), Secret: secret, Signal: signal, Proto: proto,
    Bandwidth: bw, ListenAddr: listen, DirectAddr: "", Authorize: gate.CheckOffer, OnEvent: ...})
srv := rpc.NewServer(rpc.Deps{NodeID: key.NodeID(), Proto: proto, Store: store, Lib: lib, Gate: gate})
tm := transfer.NewManager(transfer.Options{Sources: []transfer.Source{...}, OnEvent: hub.Publish})
apiSrv := api.New(api.Deps{...})

go link.Start(ctx)
go func() { for { s, err := link.Accept(ctx); if err != nil { return }; go srv.ServeSession(ctx, s) } }()
apiSrv.Serve(ctx) // 阻塞；SIGINT → cancel → 关 link/store
```

**`ls` / `pull`**：

```go
inv, _ := identity.ParseInvite(uri)
link, _ := net.New(net.Config{PeerID: randHex(8), Proto: proto, Signal: inv.Signal, Secret: "", Proto: ...})
sess, _ := link.Dial(ctx, inv.NodeID, net.DialOptions{Signal: inv.Signal, Proto: proto, Direct: inv.Direct, Timeout: 20*time.Second})
cl, _ := rpc.Dial(ctx, sess, rpc.ClientOptions{Token: inv.Token})
snap, _ := cl.ShareGet(ctx)
entry, _ := transfer.FindEntry(snap, path)          // path = "collection/entrypath"
dst, _ := library.SafeDest(outDir, path)             // 保留完整 collection/entrypath
tm := transfer.NewManager(transfer.Options{Sources: []transfer.Source{transfer.PeerSource{cl}}})
id, _ := tm.Save(ctx, path, entry, dst); tm.Wait(ctx, id)   // 进度打到 stderr
```

- `ingest` / `token` / `id` / `manifest` / `segments` 直接开存储（不要求 `serve` 在跑）：`blob.Open` + `library.Open` + `identity`。`--storage` 默认 `~/.p2pdrive`。
- `serve` 的 `/api/node` caps 包含 `chunk.v1`；`rpcStore` 嵌入 `*blob.Store` 自动满足 `rpc.ChunkStore`。
- flag 用标准库 `flag`（每个子命令一个 `FlagSet`）；env 兜底 `P2PDRIVE_*`；不引 cobra。
- 退出码：0 成功；1 运行错；2 用法错。

---

## 11. 一次 `pull` 的完整调用链（验收时照着看日志）

```
cmd/p2pdrive pull <uri> col/dir/f.bin --out ./dl
 ├ identity.ParseInvite(uri)                       → Invite{NodeID,Signal,Token,Direct}
 ├ net.New + Link.Dial(nodeID, {Signal,Proto})     → WS OFFER → ANSWER → ctl DC → ICE → QUIC → Session
 ├ rpc.Dial(sess,{Token})  = hello(stream#1)      → AdmitHello(offerMeta, token) → Caller{Scope:"col"}
 ├ Client.ShareGet(stream#2)                        → lib.SnapshotFor("col")          → ShareSnapshot
 ├ transfer.FindEntry(snapshot, "col/dir/f.bin")   → Entry{Path,Sha,Size}
 ├ transfer.Manager.Save(...):
 │    ┌ 对端声明 chunk.v1（rpc.Client.HasCap / peerRegistry 有 manifest）：
 │    │  tryChunkSave → ChunkProvider.FetchManifest(stream#3+) → 校验 fileSha/size
 │    │    → ChunkFetcher.Fetch（并发 4，x.chunk.open 逐块校验 sha + LimitReader）
 │    │    → .part.state 位图续传 → 整文件 sha256 → rename → done
 │    └ 否则回退顺序路径：
 │       PeerSource.Open(sha, off) → Client.BlobOpen(stream#3)
 │         → server: lib.Allows("col", sha) → blob.Stat → blob.Open(sha, off, n) → io.CopyN → bytes
 │       → 写 f.bin.part（追加）→ sync → 重算 sha256 → == entry.Sha → rename → done
 └ 打印 "done 123456789 bytes sha=ok"
```

---

## 12. 测试矩阵（每模块最小合约测试）

| 模块 | 测试替身 | 必须覆盖 |
|---|---|---|
| `core` | — | 金样 JSON、帧读写、错误码 |
| `blob` | 临时目录 | roundtrip / range 矩阵 / 去重 / 非法 sha |
| `net` | 两个真 `Link`（localhost） | 三承载各开 2 流收发 1 MiB；错 secret 必 LEAVE；proto 不一致拒 |
| `identity` | — | token 篡改/过期；invite roundtrip；CheckOffer 分支 |
| `library` | 临时目录 | scope/prefix 过滤；version 稳定；路径表驱动 |
| `transfer` | fake Source | 续传 / 校验失败 / 取消 |
| `rpc` | `net.Pipe` 内存流 | 4 方法全链路；hello 前 UNAUTHORIZED；越权 sha NOT_FOUND |
| `api` | `httptest` | 流程 + 鉴权 + SSE |
| `web/sdk` | `node --test` | sha256 向量；mux 对拍；invite 解析 |
| e2e（`scripts/e2e.sh`） | 两个 `serve` 进程 + 浏览器 | List / Pull（含续传）/ BrowserSave 三条黄金脚本 |

---

## 13. 每模块"第一天写什么"（按 A→F 顺序）

| 步 | 先写 | 文件 |
|---|---|---|
| A | `core` 全部 + `blob` + `library`（只读用）+ `rpc`（内存流）+ `ls` | `core/*.go` `blob/store.go` `library/*.go` `rpc/*.go` `cmd/p2pdrive/{main,cli}.go` |
| B | `net` 剪 p2ptun 4 文件 + `identity` | `net/{link,session,peerjs,ice,transport_quic,mux}.go` `identity/*.go` |
| C | `net` 接进 `rpc.Server` / `Client` | `net/transport_hy2.go` `net/netfix.go` + 改 `cmd` 的 dial |
| D | `transfer` + `pull` | `transfer/*.go` |
| E | `api` + `web/sdk` + `web/panel` | `api/*.go` `web/sdk/*.js` `web/panel/panel.html` |
| F | `web/console` + 5 条安全硬测试 + `scripts/e2e.sh` | `web/console/*` `scripts/*` |