# blob（L1 · 内容寻址存储 + 唯一索引）

## 职责
把字节按 sha256 存进 CAS（去重）并支持任意 range 读；不含合集概念、不含网络。

## 磁盘布局
- `<root>/blobs/<sha[:2]>/<sha>`：blob 本体
- `<root>/tmp/<rand>.part`：写入临时文件（与 blobs 同卷，rename 原子）
- `<root>/blob.db`：SQLite 单表 `blob(sha PK, size, name, added_at)`，`schema.sql` 内嵌，`journal_mode=WAL`、`busy_timeout=5000`

## 接口（对外只经 `api.go`）
```go
type Info struct{ Sha core.Hash; Size int64; Name string; AddedAt int64 }

func Open(root string) (*Store, error)
func (s *Store) Close() error
func (s *Store) Put(r io.Reader) (core.Hash, int64, error)
func (s *Store) PutNamed(r io.Reader, name string) (core.Hash, int64, error)
func (s *Store) Open(sha core.Hash, off, n int64) (io.ReadCloser, error) // n<=0 到末尾
func (s *Store) Stat(sha core.Hash) (Info, error)
func (s *Store) Has(sha core.Hash) bool
```

## 行为
- `Put`：1 MiB 缓冲流式算 sha → tmp → `Sync` → rename（去重：已存在则删 tmp，size 取盘上文件）→ `INSERT ... ON CONFLICT(sha) DO NOTHING`。并发 Put 同内容都成功。
- `Open(sha, off, n)`：先 `core.ValidHash`（不合规 → `BAD_REQUEST`，不拼路径）→ `os.Open` → `off<0 || off>size` → `RANGE`；`n<=0` 或超长 → clamp 到 `size-off`；`Seek(off)` + `LimitReader`。
- `Stat`：文件不存在 → `NOT_FOUND`；索引缺行但文件在 → `AddedAt=0` 兜底。
- `Has`：只 `os.Stat`，不查索引。v1 不做 Delete / GC。

## 依赖
标准库 + `core` + `modernc.org/sqlite`（纯 Go、无 cgo；driver 名 `"sqlite"`，`index_sql.go` 直接 import）。
`go.mod` / `go.sum` 只由 Integrator 改：CI 的 `deps (go mod tidy)` 步按需补 require/go.sum 到工作区（ADR-002），
合流时由 Integrator 落库；本地不 build / 不跑测试，只跑 `gofmt -w`。

## 不做什么
合集/共享/权限/网络/删除/GC/分片调度。

## 合约测试
CI：`go test ./blob/`（roundtrip 0/100 B/1 MiB/10 MiB、去重、range 矩阵、非法 sha、并发 Put 同内容、重开持久化）。