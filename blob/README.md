# blob（L1 · 内容寻址存储 + 分块索引）

## 职责
把字节按 sha256 存进 CAS（chunk / 内容寻址）并支持任意 range 读；维护 `file_manifest` / `file_chunk` 分块索引与外部文件引用；不含合集概念、不含网络。

## 磁盘布局
- `<root>/blobs/<sha[:2]>/<sha>`：chunk / 内容 CAS 文件
- `<root>/tmp/<rand>.part`：写入临时文件（与 blobs 同卷，rename 原子）
- `<root>/blob.db`：SQLite（`journal_mode=WAL`、`busy_timeout=5000`、`MaxOpenConns(1)`），三张表：
  - `blob(sha PK, size, name, added_at, ext_path, ext_mtime)`
  - `file_manifest(file_sha PK, size, chunk_size, chunk_count, name, added_at, version)`
  - `file_chunk(file_sha, idx, off, n, chunk_sha, PK(file_sha, idx))` + `file_chunk_sha` 索引
- 未正式部署：schema 直接最新，不做旧库迁移。

## 接口（对外只经 `api.go`）
```go
type Info struct { Sha core.Hash; Size int64; Name string; AddedAt int64; ExtPath string `json:"-"` }
type Segment struct { FileSha core.Hash; Index int; Off, N int64; ChunkSha core.Hash }

func Open(root string) (*Store, error)
func (s *Store) Close() error
func (s *Store) Put(r io.Reader) (core.Hash, int64, error)
func (s *Store) PutNamed(r io.Reader, name string) (core.Hash, int64, error)
func (s *Store) PutRef(filePath, name string) (core.Hash, int64, error)
func (s *Store) Open(sha core.Hash, off, n int64) (io.ReadCloser, error) // n<=0 到末尾
func (s *Store) Stat(sha core.Hash) (Info, error)
func (s *Store) Has(sha core.Hash) bool
func (s *Store) Manifest(fileSha core.Hash) (core.FileManifest, error)
func (s *Store) ManifestPage(fileSha core.Hash, after, limit int) (core.ChunkManifestResult, error)
func (s *Store) Segments(chunkSha core.Hash) ([]Segment, error)
func (s *Store) OpenChunk(fileSha core.Hash, idx int) (core.Chunk, io.ReadCloser, error)
```

## 行为
- `Put` / `PutNamed`（copy 模式）：按 1 MiB 切块写 chunk CAS + manifest；chunk `blob` 行每 256 块一个短事务，全部落盘后一个短事务写 `file_manifest` + `file_chunk`；重复内容去重。`PutRef`（默认 ingest）：单遍算整文件 sha 与块 sha，登记外部路径 + size/mtime + manifest，不复制字节。
- 外部引用只有登记进 DB 才可访问；`Open` / `Stat` / `Has` / `Manifest` / `OpenChunk` 统一解析并校验打开后同一 fd 的 size/mtime；未登记/缺失/变化 → `NOT_FOUND`，坏 ref 不回退 manifest；CAS 优先。
- `Open(sha, off, n)`：`ValidHash` 不合规 → `BAD_REQUEST`；`off<0 || off>size` → `RANGE`；`n<=0` clamp 到末尾。chunked 文件按 manifest 透明拼装；旧整文件 blob 虚拟为单 chunk manifest（`idx=0, off=0, n=size, sha=file_sha`）。
- `OpenChunk` 优先读 chunk CAS；缺失时回退父文件外部引用 range（同 fd 校验）。

## 依赖
标准库 + `core` + `modernc.org/sqlite`。

## 不做什么
合集/共享/权限/网络/删除/GC/分片调度。

## 合约测试
CI：`go test ./blob/`（roundtrip、去重、range、非法 sha、并发 Put、外部引用零拷贝/未登记 404/变更 404、chunk manifest/分页/range 透明拼装/`Segments`/空文件）。