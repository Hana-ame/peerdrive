# blob（L1 · 内容寻址存储 + 唯一索引）

## 职责
把字节按 sha256 存进 CAS（去重）并支持任意 range 读；不含合集概念、不含网络。

## 磁盘布局
- `<root>/blobs/<sha[:2]>/<sha>`：blob 本体
- `<root>/tmp/<rand>.part`：写入临时文件（与 blobs 同卷，rename 原子）
- `<root>/blob.db`：SQLite 单表 `blob(sha PK, size, name, added_at, ext_path, ext_mtime)`，`schema.sql` 内嵌，`journal_mode=WAL`、`busy_timeout=5000`

## 接口（对外只经 `api.go`）
```go
type Info struct {
    Sha core.Hash
    Size int64
    Name string
    AddedAt int64
    ExtPath string `json:"-"` // 非空表示外部引用绝对路径（仅本地）
}

func Open(root string) (*Store, error)
func (s *Store) Close() error
func (s *Store) Put(r io.Reader) (core.Hash, int64, error)
func (s *Store) PutNamed(r io.Reader, name string) (core.Hash, int64, error)
func (s *Store) PutRef(filePath, name string) (core.Hash, int64, error)
func (s *Store) Open(sha core.Hash, off, n int64) (io.ReadCloser, error) // n<=0 到末尾
func (s *Store) Stat(sha core.Hash) (Info, error)
func (s *Store) Has(sha core.Hash) bool
```

## 行为
- `Put`：1 MiB 缓冲流式算 sha → tmp → `Sync` → rename（去重：已存在则删 tmp，size 取盘上文件）→ `INSERT ... ON CONFLICT(sha) DO UPDATE SET ext_path='', ext_mtime=0, size=excluded.size`（保留旧 `name`/`added_at`，CAS 优先）。并发 Put 同内容都成功。
- `PutRef`：对普通文件流式计算 sha256（不复制进 `blobs/`），记录规范绝对路径与 `ModTime().UnixNano()`；哈希前后用同一 fd 核对 size/mtime 及路径仍是同一文件。已有 CAS 记录时不覆盖；已有外部记录时更新 ext_path/ext_mtime（同 sha 多路径以最后一次为准）。
- 外部引用只有登记进 DB 才可访问；`Open` / `Stat` / `Has` 统一走 `resolvePath`（先 CAS，CAS 不存在时仅回退 DB 的 `ext_path`），并校验打开后的 fd `size == ext_mtime 记录时的 size` 且 `mtime` 一致；缺失、变化或未登记一律 `NOT_FOUND`。该检查是尽力检测，不是密码学不可变保证。
- `Open(sha, off, n)`：先 `core.ValidHash(sha)`（不合规 → `BAD_REQUEST`，不拼路径）→ 解析/打开 → 校验 → `off<0 || off>size` → `RANGE`；`n<=0` 或超长 → clamp 到 `size-off`；`Seek(off)` + `LimitReader`。
- `Stat`：CAS 文件在但索引缺行 → `Name=""`、`AddedAt=0` 兜底；外部引用只有在登记且未变更时返回，`ExtPath` 仅外部引用非空。
- `Has`：走 `openResolved`，未登记/外部文件变化/缺失均返回 false。v1 不做 Delete / GC。
- 当前尚未正式部署，schema 直接为最新列，不做老库迁移。

## 依赖
标准库 + `core` + `modernc.org/sqlite`（纯 Go、无 cgo；driver 名 `"sqlite"`，`index_sql.go` 直接 import）。
`go.mod` / `go.sum` 只由 Integrator 改：CI 的 `deps (go mod tidy)` 步按需补 require/go.sum 到工作区（ADR-002），
合流时由 Integrator 落库；本地不 build / 不跑测试，只跑 `gofmt -w`。

## 不做什么
合集/共享/权限/网络/删除/GC/分片调度。

## 合约测试
CI：`go test ./blob/`（roundtrip 0/100 B/1 MiB/10 MiB、去重、range 矩阵、非法 sha、并发 Put 同内容、重开持久化、外部引用零拷贝/range/未登记不可访问/源文件变更或删除 404/CAS 优先）。