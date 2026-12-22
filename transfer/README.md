# transfer（L2）— 取数 / 保存

把 `core.Entry` 的字节从某个 `Source` 搬到本地文件：`.part` 续传、整文件 sha256 校验、原子改名、进度 / 取消。

## 文件

- `manager.go` — `Manager` / `Job` / `Event` / `Options` / `Save` / `List` / `Get` / `Cancel` / `Wait`
- `source.go` — `Source` / `PeerStreamer` / `LocalSource` / `PeerSource` / `FindEntry`
- `save.go` — `saveOne` 状态机（续传定位 → 逐 Source → 拷贝 → 校验 → rename）

## 接口签名

```go
type PeerStreamer interface { // rpc.Client 实现；transfer 不 import rpc
	BlobOpen(ctx context.Context, sha core.Hash, off, n int64) (io.ReadCloser, error)
}
type Source interface {
	Name() string
	Open(ctx context.Context, sha core.Hash, off int64) (io.ReadCloser, error)
}
type LocalSource struct{ Store interface{ Open(core.Hash, int64, int64) (io.ReadCloser, error) } }
type PeerSource struct{ Client PeerStreamer }

type Options struct {
	Sources []Source      // 按优先级尝试；v1 = [LocalSource, PeerSource]
	MaxJobs int           // 默认 2
	OnEvent func(Event)   // 可选；可能被并发调用
	Buffer  int           // 默认 256 KiB
}
func NewManager(opts Options) *Manager
func (m *Manager) Save(ctx context.Context, jobPath string, entry core.Entry, dst string) (id string, err error)
func (m *Manager) List() []Job
func (m *Manager) Get(id string) (Job, bool)
func (m *Manager) Cancel(id string) error
func (m *Manager) Wait(ctx context.Context, id string) (Job, error)
func FindEntry(snap core.ShareSnapshot, path string) (core.Entry, error) // "collection/entrypath"
```

## 行为

- 状态机：`queued → running → done | failed | canceled`；`Event.Type` = `transfer.start|progress|done|failed|canceled`，
  进度按 200ms 时间节流；`Wait` 只等终态（成败看 `Job.State` / `Job.Err`），`ctx` 先到返回 `ctx.Err()`。
- 续传：已有 `.part` 大小 = done；`> Size` → 截断重置；`== Size` → 跳过取数直接校验。
- 完成：`sync` → 重开 `.part` 整文件 sha256 比对 sha 与 size（不符 → 删 `.part`，failed）→ `os.Rename(part, dst)`。
- `failed` 保留 `.part` 可重试（sha/size 不符除外）；`Cancel` / 父 ctx 取消 → `canceled` 保留 `.part`。
- 落盘位置只由调用方给的 `dst` 决定；**调用方必须先经 `library.SafeDest`**，本包不拿 `entry.Path` 拼路径。

## 依赖

只 `core`（+ stdlib）。不 import `rpc` / `blob` / `library`。

## 不做什么

多源分片并发调度（v2）、转码、断点哈希状态（续传后整文件重算）、路径安全（归 `library.SafeDest`）。

## 合约测试

CI：`go test ./transfer/...`（本地不 build，见 `.github/workflows/ci.yml` 的 `go` job）。
fake `Source` 覆盖：正常 1 MiB、半截续传、`.part` 过大重置、`.part` 完整跳过源、坏字节 / 短源失败删 `.part`、
Cancel 保留 `.part`、父 ctx 取消、源回退、并发槽 `queued`、空文件、`FindEntry`、`LocalSource` / `PeerSource`。