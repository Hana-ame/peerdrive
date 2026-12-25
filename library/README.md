# library（L2 · 合集 + scope 快照 + 路径安全）

## 职责
合集的持久化增删改、scope → 带版本号的 `ShareSnapshot`、路径校验与落盘目标解析。
不管字节、不管传输、不做权限账户。

## 存储（合集不缓存；写入 tmp + rename；读改写用 `withLock`；另有一层按 scope 的 allow 集缓存）
- `<dir>/collections/<name>.json`：`core.Collection` 的格式化 JSON（entries 按 Path 排序）
- `<dir>/.lock`：`withLock(dir, fn)` 的锁文件（unix `flock(LOCK_EX)` / windows `LockFileEx`，见 `lock_unix.go` / `lock_windows.go`）
- allow 集缓存（内存）：`allowCache[scope] = {sig, set}`（`sync.Mutex`，上限 128 条，超限重建）；`sig` 是合集文件的廉价指纹（`all` = `collections/*.json` 的 name+mtime+size 串；单合集 = 该文件 `stat`），命中时只做 `ReadDir`/`Stat`，不解析 JSON、不扫 entries

## 接口（对外只经 `api.go` / `share.go`）
```go
func Open(dir string) (*Library, error)

func (l *Library) PutCollection(c core.Collection) error       // 全量替换；校验 name/路径/重复/sha/size；按 Path 排序
func (l *Library) AddEntry(collection string, e core.Entry) (core.Collection, error) // 合集不存在则建；同 Path 替换
func (l *Library) GetCollection(name string) (core.Collection, error)
func (l *Library) ListCollections() ([]core.Collection, error) // 按 Name 排序
func (l *Library) DeleteCollection(name string) error

func (l *Library) SnapshotFor(scope string) (core.ShareSnapshot, error) // ""/"all" 全量；"col[/prefix]" 过滤
func (l *Library) Allows(scope string, sha core.Hash) (bool, error)     // false,nil=不在 scope；err 保留错误码
func (l *Library) ValidScope(scope string) error                        // ""/all 通过；否则 parseRoot + 合集必须存在且合法

func ValidName(name string) bool              // ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$
func ValidEntryPath(p string) error           // 非法 → *core.Error{BAD_REQUEST}
func SafeDest(outDir, entryPath string) (string, error)
```

## 规则
- scope：`all`/`""` 全量；`col[/prefix]` 只取该合集，prefix 按路径边界匹配（`dir` 命中 `dir`、`dir/x`，不命中 `dir2`）。
- `Allows`：不在 scope → `(false, nil)`（RPC 层映射 `NOT_FOUND`）；scope 格式非法 → `BAD_REQUEST`；合集缺失 → `NOT_FOUND`；合集 JSON 损坏 → 对应错误。结果按 scope + 合集文件指纹缓存，合集增删/重写后自动失效。
- `ValidScope`：`""`/`all` → `nil`；否则 `parseRoot` 后读合集（缺失 `NOT_FOUND`、格式坏 `BAD_REQUEST`）。
- `Version` = `hex(sha256("scope="+scope+"\n"+json.Marshal(cols)))[:16]`；cols 按 Name、entries 按 Path 排序，空合集不出现，`Collections` 返回 `[]` 非 nil。
- `ValidEntryPath`：非空、≤1024；无首尾 `/`、无 `//`；每段非 `.`/`..`、无 `< > : " | ? * \` 与控制字符、不以空格/点结尾、非 Windows 保留名（CON PRN AUX NUL COM1-9 LPT1-9，带扩展名也算）、非 8.3 短名（`~` / `~<数字>` 结尾）。
- `SafeDest`：先 `ValidEntryPath`；`filepath.Rel(outDir, dst)` 不得以 `..` 开头；`dst` 或 outDir 下已存在的任一父目录段是 symlink → 拒。

## 不做什么
blob 字节读写、传输、token/权限、远端访问。

## 合约测试
CI：`go test ./library/`（CRUD、并发 AddEntry、scope/prefix 边界、version 稳定与公式、Allows 错误语义与缓存失效、ValidScope、ValidEntryPath 60+ 表驱动、SafeDest 穿越/symlink）。