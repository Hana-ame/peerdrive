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

// schemaSQL 是 blob.db 的建表脚本（blob 内容表 + file_manifest/file_chunk 分块索引），随二进制内嵌。
//
//go:embed schema.sql
var schemaSQL string

// sqliteDriver 是 SQLite 驱动注册名（modernc.org/sqlite 使用该名）。
const sqliteDriver = "sqlite"

// openIndex 打开 <root>/blob.db（SQLite，见 schema.sql）。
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
	return x.putBlobs([]blobRecord{{Sha: sha, Size: size, Name: name, AddedAt: addedAt}})
}

// putBlobs 在单个短事务里批量 upsert 内容 blob 行；chunk 写入按批调用，避免长事务锁库。
func (x *sqlIndex) putBlobs(recs []blobRecord) error {
	if len(recs) == 0 {
		return nil
	}
	tx, err := x.db.Begin()
	if err != nil {
		return core.E(core.ErrInternal, "blob: index tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(
		`INSERT INTO blob(sha, size, name, added_at, ext_path, ext_mtime) VALUES(?, ?, ?, ?, '', 0)
		 ON CONFLICT(sha) DO UPDATE SET
		   ext_path = '', ext_mtime = 0, size = excluded.size,
		   added_at = CASE WHEN blob.added_at = 0 THEN excluded.added_at ELSE blob.added_at END,
		   name = CASE WHEN blob.name = '' THEN excluded.name ELSE blob.name END`,
	)
	if err != nil {
		return core.E(core.ErrInternal, "blob: index prepare: %v", err)
	}
	defer stmt.Close()
	for _, r := range recs {
		if _, err := stmt.Exec(r.Sha, r.Size, r.Name, r.AddedAt); err != nil {
			return core.E(core.ErrInternal, "blob: index insert: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return core.E(core.ErrInternal, "blob: index commit: %v", err)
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

func (x *sqlIndex) putManifest(m manifestRecord, chunks []chunkRecord) error {
	tx, err := x.db.Begin()
	if err != nil {
		return core.E(core.ErrInternal, "blob: manifest tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(
		`INSERT INTO file_manifest(file_sha, size, chunk_size, chunk_count, name, added_at, version)
		 VALUES(?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(file_sha) DO UPDATE SET
		   size = excluded.size,
		   chunk_size = excluded.chunk_size,
		   chunk_count = excluded.chunk_count,
		   added_at = excluded.added_at,
		   version = excluded.version,
		   name = CASE WHEN file_manifest.name = '' THEN excluded.name ELSE file_manifest.name END`,
		m.FileSha, m.Size, m.ChunkSize, m.ChunkCount, m.Name, m.AddedAt, m.Version,
	)
	if err != nil {
		return core.E(core.ErrInternal, "blob: manifest upsert: %v", err)
	}
	if _, err := tx.Exec(`DELETE FROM file_chunk WHERE file_sha = ?`, m.FileSha); err != nil {
		return core.E(core.ErrInternal, "blob: manifest clear chunks: %v", err)
	}
	if len(chunks) > 0 {
		stmt, err := tx.Prepare(`INSERT INTO file_chunk(file_sha, idx, off, n, chunk_sha) VALUES(?, ?, ?, ?, ?)`)
		if err != nil {
			return core.E(core.ErrInternal, "blob: manifest chunk prepare: %v", err)
		}
		for _, c := range chunks {
			if _, err := stmt.Exec(m.FileSha, c.Index, c.Off, c.N, c.Sha); err != nil {
				_ = stmt.Close()
				return core.E(core.ErrInternal, "blob: manifest chunk insert: %v", err)
			}
		}
		if err := stmt.Close(); err != nil {
			return core.E(core.ErrInternal, "blob: manifest chunk close: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return core.E(core.ErrInternal, "blob: manifest commit: %v", err)
	}
	return nil
}

func (x *sqlIndex) manifest(fileSha string) (manifestRecord, bool, error) {
	var m manifestRecord
	err := x.db.QueryRow(
		`SELECT file_sha, size, chunk_size, chunk_count, name, added_at, version
		 FROM file_manifest WHERE file_sha = ?`, fileSha,
	).Scan(&m.FileSha, &m.Size, &m.ChunkSize, &m.ChunkCount, &m.Name, &m.AddedAt, &m.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return manifestRecord{}, false, nil
	}
	if err != nil {
		return manifestRecord{}, false, core.E(core.ErrInternal, "blob: manifest select: %v", err)
	}
	return m, true, nil
}

func (x *sqlIndex) manifestChunks(fileSha string, after, limit int) ([]chunkRecord, error) {
	rows, err := x.db.Query(
		`SELECT idx, off, n, chunk_sha FROM file_chunk
		 WHERE file_sha = ? AND idx >= ? ORDER BY idx LIMIT ?`,
		fileSha, after, limit,
	)
	if err != nil {
		return nil, core.E(core.ErrInternal, "blob: chunks select: %v", err)
	}
	defer rows.Close()
	out := make([]chunkRecord, 0, limit)
	for rows.Next() {
		var c chunkRecord
		if err := rows.Scan(&c.Index, &c.Off, &c.N, &c.Sha); err != nil {
			return nil, core.E(core.ErrInternal, "blob: chunks scan: %v", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, core.E(core.ErrInternal, "blob: chunks rows: %v", err)
	}
	return out, nil
}

func (x *sqlIndex) chunksInRange(fileSha string, start, end int64) ([]chunkRecord, error) {
	rows, err := x.db.Query(
		`SELECT idx, off, n, chunk_sha FROM file_chunk
		 WHERE file_sha = ? AND off < ? AND off + n > ? ORDER BY idx`,
		fileSha, end, start,
	)
	if err != nil {
		return nil, core.E(core.ErrInternal, "blob: range chunks select: %v", err)
	}
	defer rows.Close()
	out := make([]chunkRecord, 0, 8)
	for rows.Next() {
		var c chunkRecord
		if err := rows.Scan(&c.Index, &c.Off, &c.N, &c.Sha); err != nil {
			return nil, core.E(core.ErrInternal, "blob: range chunks scan: %v", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, core.E(core.ErrInternal, "blob: range chunks rows: %v", err)
	}
	return out, nil
}

func (x *sqlIndex) chunk(fileSha string, idx int) (chunkRecord, bool, error) {
	var c chunkRecord
	err := x.db.QueryRow(
		`SELECT idx, off, n, chunk_sha FROM file_chunk WHERE file_sha = ? AND idx = ?`,
		fileSha, idx,
	).Scan(&c.Index, &c.Off, &c.N, &c.Sha)
	if errors.Is(err, sql.ErrNoRows) {
		return chunkRecord{}, false, nil
	}
	if err != nil {
		return chunkRecord{}, false, core.E(core.ErrInternal, "blob: chunk select: %v", err)
	}
	return c, true, nil
}

func (x *sqlIndex) segments(chunkSha string) ([]segmentRecord, error) {
	rows, err := x.db.Query(
		`SELECT file_sha, idx, off, n FROM file_chunk WHERE chunk_sha = ? ORDER BY file_sha, idx`,
		chunkSha,
	)
	if err != nil {
		return nil, core.E(core.ErrInternal, "blob: segments select: %v", err)
	}
	defer rows.Close()
	out := make([]segmentRecord, 0, 4)
	for rows.Next() {
		var s segmentRecord
		if err := rows.Scan(&s.FileSha, &s.Index, &s.Off, &s.N); err != nil {
			return nil, core.E(core.ErrInternal, "blob: segments scan: %v", err)
		}
		s.ChunkSha = core.Hash(chunkSha)
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, core.E(core.ErrInternal, "blob: segments rows: %v", err)
	}
	return out, nil
}

func (x *sqlIndex) close() error { return x.db.Close() }
