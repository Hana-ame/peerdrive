# Lane B STATUS (1214/storage)
- D1 blob: 完成 — api.go/store.go/schema.sql/index_sql.go（modernc.org/sqlite，<root>/blob.db WAL+busy_timeout=5000）+ store_test.go（roundtrip/去重/range 矩阵/非法 sha/并发 Put/SQLite 头）。
- D2 library: 完成 — api.go/library.go/share.go/path.go + 测试（collections、share/scope/version、ValidName/ValidEntryPath/SafeDest、穿越用例）。
- D3/D5: withLock（unix flock / windows LockFileEx）+ 并发 AddEntry；Windows 路径表（保留名、尾随空格/点、8.3 `~`）；穿越表驱动用例在 path_test.go。
- 依赖: blob import modernc.org/sqlite，靠 CI `go mod tidy` 兜底（ADR-002）；合流时请 Integrator 把 go.mod/go.sum 落库。