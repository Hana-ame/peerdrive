PRAGMA journal_mode=WAL;
PRAGMA busy_timeout=5000;
CREATE TABLE IF NOT EXISTS blob(
  sha      TEXT PRIMARY KEY,
  size     INTEGER NOT NULL,
  name     TEXT    NOT NULL DEFAULT '',
  added_at INTEGER NOT NULL
);