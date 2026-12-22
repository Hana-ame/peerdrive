package blob

import (
	"database/sql"
	_ "embed"
	"errors"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/Hana-ame/peerdrive/core"
)

// schemaSQL 是 blob.db 的唯一建表脚本（单表 blob），随二进制内嵌。
//
//go:embed schema.sql
var schemaSQL string

// sqliteDriver 是 SQLite 驱动注册名（modernc.org/sqlite 使用该名）。
const sqliteDriver = "sqlite"

// openIndex 打开 <root>/blob.db（SQLite 单表 blob，见 schema.sql）。
// 依赖 modernc.org/sqlite 由 CI 的 `go mod tidy` 按需补 require/go.sum（ADR-002）。
func openIndex(root string) (index, error) { return openSQLIndex(root) }

type sqlIndex struct {
	db *sql.DB
}

func openSQLIndex(root string) (*sqlIndex, error) {
	dbPath := filepath.Join(root, "blob.db")
	db, err := sql.Open(sqliteDriver, dbPath)
	if err != nil {
		return nil, core.E(core.ErrInternal, "blob: open db: %v", err)
	}
	// 单连接：PRAGMA busy_timeout 是 per-connection 的，单连接才能保证 schema.sql 里的
	// PRAGMA（WAL / busy_timeout=5000）对后续每条语句都生效。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, stmt := range splitSQL(schemaSQL) {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, core.E(core.ErrInternal, "blob: schema: %v", err)
		}
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, core.E(core.ErrInternal, "blob: ping db: %v", err)
	}
	return &sqlIndex{db: db}, nil
}

func splitSQL(script string) []string {
	parts := strings.Split(script, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (x *sqlIndex) put(sha string, size int64, name string, addedAt int64) error {
	_, err := x.db.Exec(
		`INSERT INTO blob(sha, size, name, added_at, ext_path, ext_mtime) VALUES(?, ?, ?, ?, '', 0)
		 ON CONFLICT(sha) DO UPDATE SET ext_path = '', ext_mtime = 0, size = excluded.size`,
		sha, size, name, addedAt,
	)
	if err != nil {
		return core.E(core.ErrInternal, "blob: index insert: %v", err)
	}
	return nil
}

func (x *sqlIndex) putRef(sha string, size int64, name string, addedAt int64, extPath string, extMtime int64) error {
	_, err := x.db.Exec(
		`INSERT INTO blob(sha, size, name, added_at, ext_path, ext_mtime) VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(sha) DO UPDATE SET size = excluded.size, ext_path = excluded.ext_path, ext_mtime = excluded.ext_mtime
		 WHERE blob.ext_path <> ''`,
		sha, size, name, addedAt, extPath, extMtime,
	)
	if err != nil {
		return core.E(core.ErrInternal, "blob: index ref insert: %v", err)
	}
	return nil
}

func (x *sqlIndex) get(sha string) (record, bool, error) {
	var r record
	err := x.db.QueryRow(`SELECT size, name, added_at, ext_path, ext_mtime FROM blob WHERE sha = ?`, sha).
		Scan(&r.Size, &r.Name, &r.AddedAt, &r.ExtPath, &r.ExtMtime)
	if errors.Is(err, sql.ErrNoRows) {
		return record{}, false, nil
	}
	if err != nil {
		return record{}, false, core.E(core.ErrInternal, "blob: index select: %v", err)
	}
	return r, true, nil
}

func (x *sqlIndex) close() error { return x.db.Close() }
