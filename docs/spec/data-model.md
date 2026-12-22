# 数据模型与存储（1214 / MVP-1 分块）— 1 页速览

> 冻结契约：`约定.md` §4；分块决策见 `docs/adr/003-mvp1-chunking.md`；实现签名：`docs/spec/modules.md` §1 / §2 / §5 / §6。
> 协议仍为 v1：分块是节点内部存储升级 + `hello.caps: "chunk.v1"` + additive `x.chunk.*`，核心 4 方法与 `ShareSnapshot` 结构未改。

## 1. 线上/内存类型（`core/types.go` + `core/chunk.go`）

```
Blob           = sha256 + size（无独立类型：Blob 即 <Sha, Size>）
Entry          { "path": "dir/a.bin", "sha": "<64hex>", "size": 123 }
Collection     { "name": "colA", "entries": [Entry...] }      // entries 永远按 path 字典序
ShareSnapshot  { "version": "<16hex>", "collections": [Collection...] }
NodeInfo       { "nodeId": "<32hex>", "proto": "quic", "caps": [] }
Chunk          { "i": idx, "off": int64, "n": int64, "sha": "<chunk sha256>" }
FileManifest   { "fileSha": "<64hex>", "size": int64, "chunkSize": 1048576,
                 "chunkCount": int, "chunks": [Chunk...] }
```

- `Hash` = 64 位小写 hex sha256，必须过 `core.ValidHash`。
- `Entry.path`：相对合集根、`/` 分隔；禁止 `..`、绝对路径、反斜杠、盘符、Windows 保留名、尾随空格/点、控制字符（`library.ValidEntryPath`）。
- 常量：`core.ChunkSize = 1 MiB`、`core.ChunkCaps = "chunk.v1"`、`core.ChunkManifestPageDefault = 256`、`core.ChunkManifestPageMax = 1024`。
- 分块规则：`file_sha` = 完整文件 sha256；`chunk_sha` = 片段 sha256；`off` 连续、`n > 0`，最后一块可小于 `chunkSize`；空文件 `size == 0, chunk_count == 0`（无 `file_chunk` 行）。
- 读取鉴权只按 `(scope, fileSha)`，不提供按裸 `chunk_sha` 查询的入口；同一 `chunk_sha` 可出现在多个文件的 manifest 中（`file_chunk_sha` 索引支持 `Segments(chunk_sha)` 反查，仅本地查询）。

## 2. 磁盘布局（`--storage DIR`，默认 `~/.p2pdrive`）

```
<storage>/
  node.key                    Ed25519 seed（hex，0600）
  blob.db                     SQLite（WAL，busy_timeout=5000）
  blobs/<sha[:2]>/<sha>       chunk / 内容 CAS 文件（内容寻址）
  tmp/<rand>.part             Put 的临时文件 → 写完 rename
  collections/<name>.json     合集（原子写：tmp + rename）
```

SQLite 表（**节点内部存储升级**，未正式部署，schema 直接最新，不做旧库迁移）：

```sql
CREATE TABLE IF NOT EXISTS blob (
  sha       TEXT PRIMARY KEY,          -- chunk sha 或整文件 sha
  size      INTEGER NOT NULL,
  name      TEXT NOT NULL DEFAULT '',
  added_at  INTEGER NOT NULL,          -- unix 秒
  ext_path  TEXT NOT NULL DEFAULT '',  -- 非空：外部引用绝对路径（仅 PutRef / ingest --ref 登记）
  ext_mtime INTEGER NOT NULL DEFAULT 0 -- 登记时 ModTime().UnixNano()
);

CREATE TABLE IF NOT EXISTS file_manifest (
  file_sha    TEXT PRIMARY KEY,        -- 完整文件 sha256
  size        INTEGER NOT NULL,
  chunk_size  INTEGER NOT NULL,        -- 第一版固定 1 MiB
  chunk_count INTEGER NOT NULL,
  name        TEXT NOT NULL DEFAULT '',
  added_at    INTEGER NOT NULL,
  version     INTEGER NOT NULL DEFAULT 1
  -- 不预留 signer / sig：未来跨节点签名时再 ALTER TABLE
);

CREATE TABLE IF NOT EXISTS file_chunk (
  file_sha  TEXT NOT NULL,
  idx       INTEGER NOT NULL,
  off       INTEGER NOT NULL,
  n         INTEGER NOT NULL,
  chunk_sha TEXT NOT NULL,
  PRIMARY KEY(file_sha, idx)
);
CREATE INDEX IF NOT EXISTS file_chunk_sha ON file_chunk(chunk_sha);
```

- **ref 模式（默认）**：零拷贝。`PutRef` 单遍流式计算完整 sha 与每块 sha，写 `blob` 的外部引用行 + `file_manifest` + `file_chunk`，不写 `blobs/`。只有通过 `PutRef` / `ingest` 登记的文件可访问；未登记、源文件缺失或 size/mtime 变化一律 `NOT_FOUND`（404）。
- **copy 模式（`--copy`）**：按 1 MiB 切块写 chunk CAS（`blobs/<chunk_sha[:2]>/<chunk_sha>`），`blob` 行短事务批量 upsert（每 256 块），全部落盘后一个短事务写 `file_manifest + file_chunk`；CAS 优先于同内容外部引用（清 `ext_path`）。
- **读取兼容**：`blob.open` / `blob.Stat` / `Has` 透明支持 chunked 文件（按 manifest 拼 range）；旧整文件 blob（无 manifest 行）虚拟成单 chunk manifest（`idx=0, off=0, n=size, sha=file_sha`）。
- 外部引用失效判断：`resolvePath` 先找 CAS，缺失才回退 `blob.ext_path`；打开后同一 fd 调 `f.Stat()` 校验 size/mtime。若 `blob` 行 `ext_path != ""` 且校验失败，直接 `NOT_FOUND`，不回退 manifest。
- `ChunkFetcher` 落盘使用 `.part` + `.part.state`（`{fileSha,size,chunkSize,chunkCount,bitmap}`）；状态缺失或不匹配时截断清空 `.part` 重来，位图更新走临时文件 + 原子 rename；空文件显式落 0 字节文件再 rename。

## 3. 共享快照

- scope 语法：`all`（全量）| `col`（整个合集）| `col/prefix`（路径前缀，按路径段边界：`dir` 不命中 `dir2`）。
- `version = sha256("scope=" + scope + "\n" + canonical JSON)[:16]`；canonical = collections 按 name 排序、entries 按 path 排序后的紧凑 JSON。
- `library.Allows(scope, sha)`：sha 出现在该 scope 过滤后的快照里才放行；否则 `NOT_FOUND`。

## 4. 不变式

- 没有 `file_meta` / `file_providers` / `file_index` 三张表，没有双写，没有 sync 游标；`file_manifest` / `file_chunk` 是分块索引。
- 对外只暴露 `ShareSnapshot`，不暴露本地全量索引。
- `blob.open`：`off` 缺省 0；`n<=0` 到末尾；返回 `min(n, size-off)` 字节；越界 → `RANGE`；不在 scope → `NOT_FOUND`；chunked 文件由 `blob.open` 内部拼装，旧客户端无感知。
- `x.chunk.manifest` 只返回 `Library.Allows(scope, fileSha)` 为真的文件；`x.chunk.open` 鉴权后才按 `(fileSha, idx)` 打开 chunk。
- `.part` 顺序续传：已有字节数即 `off`；写满 `entry.size` 后整文件 sha256 比对，不符删 `.part`；一致再原子 rename。
- `ChunkFetcher`：并发 chunk 下载（默认 4）、错误重试上限（默认 3）；不可重试错误（`NOT_FOUND` / `UNAUTHORIZED` / `BAD_REQUEST` / `RANGE` / `UNSUPPORTED`）立即失败；每次读取用 `io.LimitReader(rc, chunk.N+1)` 防超大流/OOM；全部完成后整文件 sha256 校验再原子 rename。