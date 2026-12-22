# library（L2 · 合集 + 共享范围 + 路径安全）

## 职责
合集的持久化增删改、share scope → 带版本号的 `ShareSnapshot`、路径校验与落盘目标解析。
不管字节、不管传输、不做权限账户。

## 存储（不做内存缓存，每次读盘；写入 tmp + rename；读改写用 `withLock`）
- `<dir>/collections/<name>.json`：`core.Collection` 的格式化 JSON（entries 按 Path 排序）
- `<dir>/share.json`：`Scope{Roots []string}`
- `<dir>/.lock`：`withLock(dir, fn)` 的锁文件（unix `flock(LOCK_EX)` / windows `LockFileEx`，见 `lock_unix.go` / `lock_windows.go`）

## 接口（对外只经 `api.go`）
```go
type Scope struct{ Roots []string }
func Open(dir string) (*Library, error)

func (l *Library) PutCollection(c core.Collection) error       // 全量替换；校验 name/路径/重复/sha/size；按 Path 排序
func (l *Library) AddEntry(collection string, e core.Entry) (core.Collection, error) // 合集不存在则建；同 Path 替换
func (l *Library) GetCollection(name string) (core.Collection, error)
func (l *Library) ListCollections() ([]core.Collection, error) // 按 Name 排序
func (l *Library) DeleteCollection(name string) error

func (l *Library) SetScope(s Scope) error                      // roots 合法且合集存在
func (l *Library) Scope() Scope                                // share.json 缺失/损坏 → 空 Roots
func (l *Library) Snapshot() core.ShareSnapshot                // 按 Scope() 过滤（多 root 并集去重）
func (l *Library) SnapshotFor(scope string) (core.ShareSnapshot, error) // ""/"all" 全量；"col[/prefix]" 过滤
func (l *Library) Allows(scope string, sha core.Hash) bool

func ValidName(name string) bool              // ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$
func ValidEntryPath(p string) error           // 非法 → *core.Error{BAD_REQUEST}
func SafeDest(outDir, entryPath string) (string, error)
```

## 规则
- scope：`all`/`""` 全量；`col[/prefix]` 只取该合集，prefix 按路径边界匹配（`dir` 命中 `dir`、`dir/x`，不命中 `dir2`）。
- `Version` = `hex(sha256("scope="+scope+"\n"+json.Marshal(cols)))[:16]`；cols 按 Name、entries 按 Path 排序，空合集不出现，`Collections` 返回 `[]` 非 nil。`Snapshot()` 的 scope 串 = 排序后的 roots 用 `,` 连接。
- `ValidEntryPath`：非空、≤1024；无首尾 `/`、无 `//`；每段非 `.`/`..`、无 `< > : " | ? * \` 与控制字符、不以空格/点结尾、非 Windows 保留名（CON PRN AUX NUL COM1-9 LPT1-9，带扩展名也算）、非 8.3 短名（`~` / `~<数字>` 结尾）。
- `SafeDest`：先 `ValidEntryPath`；`filepath.Rel(outDir, dst)` 不得以 `..` 开头；`dst` 或 outDir 下已存在的任一父目录段是 symlink → 拒。

## 不做什么
blob 字节读写、传输、token/权限、远端访问。

## 合约测试
CI：`go test ./library/`（CRUD、并发 AddEntry、scope/prefix 边界、version 稳定与公式、Allows、ValidEntryPath 60+ 表驱动、SafeDest 穿越/symlink）。