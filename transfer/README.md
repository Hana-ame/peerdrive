# transfer（L2）— 取数 / 保存 / 分块下载

把 `core.Entry` 的字节从某个 `Source`（或 `ChunkSource`）搬到本地文件：顺序 `.part` 续传或分块并发下载、校验、原子改名、进度/取消。

## 文件

- `manager.go` — `Manager` / `Job` / `Event` / `Options` / `Save` / `List` / `Get` / `Cancel` / `Wait`
- `source.go` — `Source` / `PeerStreamer` / `LocalSource` / `PeerSource` / `FindEntry`
- `save.go` — `saveOne` 顺序状态机
- `chunked.go` — `ChunkSource` / `ChunkProvider` / `ChunkTask` / `ChunkFetcher`（并发分块 + `.part.state` 位图续传）
- `chunk_save.go` — `tryChunkSave`（manifest 拉取与回退判断）

## 接口签名

```go
type PeerStreamer interface { BlobOpen(ctx context.Context, sha core.Hash, off, n int64) (io.ReadCloser, error) }
type Source interface { Name() string; Open(ctx context.Context, sha core.Hash, off int64) (io.ReadCloser, error) }
type ChunkSource interface { OpenChunk(ctx context.Context, fileSha core.Hash, idx int) (io.ReadCloser, error) }
type ChunkProvider interface {
    ChunkSource
    FetchManifest(ctx context.Context, fileSha core.Hash) (core.FileManifest, error)
}

type Options struct {
    Sources []Source          // 顺序回退来源；v1 = [LocalSource, PeerSource]
    MaxJobs int               // 默认 2
    OnEvent func(Event)       // 可选；可能并发调用
    Buffer  int               // 默认 256 KiB
    ChunkProviders []ChunkProvider // 对端声明 chunk.v1 时优先走分块
    ChunkConcurrency int      // 默认 4
    ChunkMaxAttempts int      // 默认 3
}
func NewManager(opts Options) *Manager
func (m *Manager) Save(ctx context.Context, jobPath string, entry core.Entry, dst string) (id string, err error)
func (m *Manager) List() []Job
func (m *Manager) Get(id string) (Job, bool)
func (m *Manager) Cancel(id string) error
func (m *Manager) Wait(ctx context.Context, id string) (Job, error)
func FindEntry(snap core.ShareSnapshot, path string) (core.Entry, error)
```

## 行为

- 状态机：`queued → running → done | failed | canceled`；每任务 1 goroutine，默认并发 2；进度 200ms 节流；`OnEvent` 收到 `transfer.start|progress|done|failed|canceled`。
- `tryChunkSave`：`ChunkProvider` 返回的 manifest 与 entry 的 `sha/size` 匹配时用 `ChunkFetcher`；取不到或元数据不匹配回退 `saveOne`；`ChunkFetcher.Fetch` 一旦开始失败则任务直接 failed。
- `ChunkFetcher`：并发拉块（默认 4），每块须通过 `io.LimitReader(rc, N+1)`、长度与 chunk sha256 校验；`NOT_FOUND`/`UNAUTHORIZED`/`BAD_REQUEST`/`RANGE`/`UNSUPPORTED` 不重试；网络/校验错误重试到上限（默认 3）。
- `.part.state`：`{fileSha,size,chunkSize,chunkCount,bitmap}`；缺失/不匹配或 `.part` 大小 ≠ `size` 时截断清空重来；位图用临时文件 + 原子 rename 更新；空文件显式写 0 字节；全部完成后整文件 sha256 校验再 rename。
- `saveOne`：已有 `.part` 大小即偏移；`> size` 截断重置；`== size` 跳过源直接校验；整文件 sha256 + size 通过后 `os.Rename`；不符删 `.part`；取消/失败保留 `.part`（校验不符除外）。
- 落盘位置只由调用方 `dst` 决定；调用方须先经 `library.SafeDest`。

## 依赖 / 不做什么

只 `core` + stdlib；不 import `rpc` / `blob` / `library`。不做多源调度策略（留给独立 repo）、转码、路径安全。

## 合约测试
CI：`go test ./transfer/...`（本地不 build）。覆盖顺序续传/取消/回退/fake Source，以及 ChunkFetcher 位图续传、重试分级、LimitReader 防超大流、空文件、manifest 不匹配回退与整文件校验。