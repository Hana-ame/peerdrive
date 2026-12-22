PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;
CREATE TABLE IF NOT EXISTS blob(
  sha       TEXT PRIMARY KEY,
  size      INTEGER NOT NULL,
  name      TEXT    NOT NULL DEFAULT '',
  added_at  INTEGER NOT NULL,
  ext_path  TEXT    NOT NULL DEFAULT '',
  ext_mtime INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS file_manifest(
  file_sha    TEXT PRIMARY KEY,
  size        INTEGER NOT NULL,
  chunk_size  INTEGER NOT NULL,
  chunk_count INTEGER NOT NULL,
  name        TEXT    NOT NULL DEFAULT '',
  added_at    INTEGER NOT NULL,
  version     INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS file_chunk(
  file_sha  TEXT    NOT NULL,
  idx       INTEGER NOT NULL,
  off       INTEGER NOT NULL,
  n         INTEGER NOT NULL,
  chunk_sha TEXT    NOT NULL,
  PRIMARY KEY(file_sha, idx)
);

CREATE INDEX IF NOT EXISTS file_chunk_sha ON file_chunk(chunk_sha);