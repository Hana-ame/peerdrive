# 数据模型与存储（1214）— 1 页速览

> 冻结契约：`约定.md` §4；实现签名：`docs/spec/modules.md` §1 / §2 / §5。

## 1. 线上类型（`core/types.go`，JSON tag 即字段名）

```
Blob           = sha256 + size（无独立类型：Blob 即 <Sha, Size>）
Entry          { "path": "dir/a.bin", "sha": "<64hex>", "size": 123 }
Collection     { "name": "colA", "entries": [Entry...] }      // entries 永远按 path 字典序
ShareSnapshot  { "version": "<16hex>", "collections": [Collection...] }
NodeInfo       { "nodeId": "<32hex>", "proto": "quic", "caps": [] }
```

- `Hash` = 64 位小写 hex sha256，必须过 `core.ValidHash`。
- `Entry.path`：相对合集根、`/` 分隔；禁止 `..`、绝对路径、反斜杠、盘符、Windows 保留名、尾随空格/点、控制字符（`library.ValidEntryPath`）。

## 2. 磁盘布局（`--storage DIR`，默认 `~/.p2pdrive`）

```
<storage>/
  node.key                    Ed25519 seed（hex，0600）
  blob.db                     SQLite（WAL，busy_timeout=5000）
  blobs/<sha[:2]>/<sha>       CAS 文件（内容寻址）
  tmp/<rand>.part             Put 的临时文件 → 写完 rename
  collections/<name>.json     合集（原子写：tmp + rename）
  share.json                  { "roots": ["colA", "colA/dir"] }
```

唯一索引表（SQLite **只有这一张**）：

```sql
CREATE TABLE IF NOT EXISTS blob (
  sha       TEXT PRIMARY KEY,   -- 64hex
  size      INTEGER NOT NULL,
  name      TEXT NOT NULL DEFAULT '',
  added_at  INTEGER NOT NULL,   -- unix 秒
  ext_path  TEXT NOT NULL DEFAULT '',  -- 非空：外部引用绝对路径（仅 PutRef/ingest --ref 登记）
  ext_mtime INTEGER NOT NULL DEFAULT 0 -- 登记时 ModTime().UnixNano()
);
```

- 外部引用（`ext_path` 非空）不复制进 `blobs/`；只有 `PutRef`/`ingest --ref` 写入 DB 的文件可访问，未登记、文件缺失或 size/mtime 变化一律 `NOT_FOUND`。
- 尚无正式部署，schema 直接为最新列，不做旧库迁移。

## 3. 共享快照

- scope 语法：`all`（全量）| `col`（整个合集）| `col/prefix`（路径前缀，按路径段边界：`dir` 不命中 `dir2`）。
- `version = sha256("scope=" + scope + "\n" + canonical JSON)[:16]`；canonical = collections 按 name 排序、entries 按 path 排序后的紧凑 JSON。
- `library.Allows(scope, sha)`：sha 出现在该 scope 过滤后的快照里才放行；否则 `NOT_FOUND`。

## 4. 不变式

- 没有 `file_meta` / `file_providers` / `file_index` 三张表，没有双写，没有 sync 游标。
- 对外只暴露 `ShareSnapshot`，不暴露本地全量索引。
- `blob.open`：`off` 缺省 0；`n<=0` 到末尾；返回 `min(n, size-off)` 字节；越界 → `RANGE`；不在 scope → `NOT_FOUND`。
- `.part` 续传：已有字节数即 `off`；写满 `entry.size` 后整文件 sha256 比对，不符删 `.part`；一致再原子 rename。