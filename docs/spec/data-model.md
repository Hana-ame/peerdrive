# 数据模型与存储（1214 / MVP-1 分块）— 1 页速览

> 契约：`约定.md` §4；分块决策：`docs/adr/003-mvp1-chunking.md`；代码：`core/types.go`、`core/chunk.go`、`blob/schema.sql`、`blob/store.go`。
> 协议仍为 v1：分块 = 节点内部存储升级 + `hello.caps: "chunk.v1"` + additive `x.chunk.*`；核心 4 方法与 `ShareSnapshot` 结构未改。

## 1. 类型（`core`）

```
Entry          { "path": "dir/a.bin", "sha": "<64hex>", "size": 123 }
Collection     { "name": "colA", "entries": [Entry...] }      // entries 永远按 path 字典序
ShareSnapshot  { "version": "<16hex>", "collections": [Collection...] }
NodeInfo       { "nodeId": "<32hex>", "proto": "quic", "caps": [] }
Chunk          { "i": idx, "off": int64, "n": int64, "sha": "<chunk sha256>" }
FileManifest   { "fileSha": "<64hex>", "size": int64, "chunkSize": 1048576,
                 "chunkCount": int, "chunks": [Chunk...] }
ChunkManifestParams { "fileSha", "after", "limit" }
ChunkManifestResult { "fileSha", "size", "chunkSize", "chunkCount", "chunks": [], "next" }
ChunkOpenParams     { "fileSha", "idx" }
ChunkOpenHeader     { "fileSha", "idx", "sha", "size" }
ShareGetParams      { "after", "limit" }     // 可选；零值 = 整份快照
ShareGetResult      { "snapshot": ShareSnapshot, "next"?: "..." }
```

- `Hash` = 64 位小写 hex sha256，必须过 `core.ValidHash`。
- `Entry.path`：相对合集根、`/` 分隔；禁止 `..`、绝对路径、反斜杠、盘符、Windows 保留名、尾随空格/点、控制字符（`library.ValidEntryPath`）。
- 常量：`core.ChunkSize = 1 MiB`、`core.ChunkCaps = "chunk.v1"`、`core.ChunkManifestPageDefault = 256`、`core.ChunkManifestPageMax = 1024`、`core.SharePageCaps = "share.page.v1"`、`core.SharePageDefault = 512`、`core.SharePageMax = 2000`。
- 分块规则：`file_sha` = 完整文件 sha256；`chunk_sha` = 片段 sha256；`off` 连续、`n > 0`，最后一块可小于 `chunkSize`；空文件 `size == 0, chunk_count == 0`（无 `file_chunk` 行）。

## 2. 磁盘布局（`--storage DIR`，默认 `$P2PDRIVE_STORAGE` 或 `~/.p2pdrive`）

```
<storage>/
  node.key                    Ed25519 seed（hex + 换行，0600）
  blob.db                     SQLite（WAL，busy_timeout=5000，MaxOpenConns=1）
  blobs/<sha[:2]>/<sha>       chunk / 内容 CAS 文件（内容寻址）
  tmp/<rand>.part             Put 的临时文件 → 写完 rename
  collections/<name>.json     合集（原子写：tmp + rename）
  revoked-tokens.txt          已吊销 share token 的 TokenID（每行一个，0600，tmp+rename 原子写）
  .lock                       合集锁文件
```

SQLite 表（`blob/schema.sql`，未正式部署，schema 直接最新，不做旧库迁移）：

```sql
CREATE TABLE IF NOT EXISTS blob(
  sha       TEXT PRIMARY KEY,          -- chunk sha 或整文件 sha
  size      INTEGER NOT NULL,
  name      TEXT NOT NULL DEFAULT '',
  added_at  INTEGER NOT NULL,          -- unix 秒
  ext_path  TEXT NOT NULL DEFAULT '',  -- 非空：外部引用绝对路径（PutRef / ingest 默认）
  ext_mtime INTEGER NOT NULL DEFAULT 0 -- 登记时 ModTime().UnixNano()
);

CREATE TABLE IF NOT EXISTS file_manifest(
  file_sha    TEXT PRIMARY KEY,
  size        INTEGER NOT NULL,
  chunk_size  INTEGER NOT NULL,        -- 第一版固定 1 MiB
  chunk_count INTEGER NOT NULL,
  name        TEXT NOT NULL DEFAULT '',
  added_at    INTEGER NOT NULL,
  version     INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS file_chunk(
  file_sha  TEXT NOT NULL,
  idx       INTEGER NOT NULL,
  off       INTEGER NOT NULL,
  n         INTEGER NOT NULL,
  chunk_sha TEXT NOT NULL,
  PRIMARY KEY(file_sha, idx)
);
CREATE INDEX IF NOT EXISTS file_chunk_sha ON file_chunk(chunk_sha);
```

## 3. 写入模式

- **ref 模式（`ingest` 默认 / `PutRef`）**：零拷贝。单遍流式算完整 sha 与每块 sha，写 `blob` 外部引用行 + `file_manifest` + `file_chunk`，不写 `blobs/`。哈希前后核对同一 fd 的 size/mtime 与路径未变。
- **copy 模式（`--copy` / `Put` / `PutNamed`）**：按 1 MiB 切块写 chunk CAS（`blobs/<chunk_sha[:2]>/<chunk_sha>`）；`blob` 行每 256 块短事务 upsert；全部落盘后一个短事务写 `file_manifest + file_chunk`。CAS 优先于同内容外部引用（清 `ext_path`）。
- 去重：相同 chunk 内容共享 CAS 文件；`file_chunk_sha` 支持 `Store.Segments(chunk_sha)` 本地反查（不上 RPC）。
- 未登记的外部文件不可访问；读取时 `resolvePath` 先找 CAS，缺失且 `ext_path != ""` 才回退外部路径；打开后对同一 fd 校验 size/mtime，失败统一 `NOT_FOUND`，**坏 ref 不回退 manifest**。

## 4. 读取与兼容

- `blob.Open/Stat/Has` 透明支持 chunked 文件：优先整文件路径（CAS 或外部 ref），否则按 manifest 找到覆盖 `[off, off+n)` 的块；chunk 读取优先 chunk CAS，缺失时回退父文件外部引用的 range 并校验同一 fd。
- 旧整文件 blob（无 manifest 行）虚拟为单 chunk manifest：`idx=0, off=0, n=size, sha=file_sha`。
- `Open`：`off` 缺省 0；`n<=0` 到末尾；返回 `min(n, size-off)`；越界 → `RANGE`；不在 scope → `NOT_FOUND`；空 blob `off==0` 返回 0 字节。
- `Manifest` / `ManifestPage` 对 ref 文件会校验可用性；源文件被改/删除返回 `NOT_FOUND`。

## 5. 共享快照

- scope 语法：`all`（全量）| `col`（整个合集）| `col/prefix`（路径前缀，按路径段边界：`dir` 不命中 `dir2`）。
- `version = sha256("scope=" + scope + "\n" + canonical JSON)[:16]`；canonical = collections 按 name 排序、entries 按 path 排序后的紧凑 JSON。
- `library.Allows(scope, sha)` 返回 `(bool, error)`：sha 出现在该 scope 过滤后的快照里 → `(true, nil)`；不在 → `(false, nil)`（RPC 层映射 `NOT_FOUND`）；scope 语法非法 / 合集缺失 / 合集 JSON 损坏 → `error` 并保留 `core` 错误码。
- allow 集按 scope 缓存（`allowCache[scope] = {sig, set}`，上限 128 条，超限重建）：`sig` 来自廉价指纹（`all` = `collections/*.json` 的 name+mtime+size 串；单合集 = `stat` 该文件）；命中缓存时不读/不解析合集 JSON、不全表扫描 entries；合集增删或重写后指纹变化自动失效。
- `library.ValidScope(scope)`：`""`/`all` 合法；否则 `parseRoot` 后读合集，缺失 `NOT_FOUND`、格式坏 `BAD_REQUEST`（`POST /api/share/token` 签发前调用）。
- `POST /api/share/token` 只签发 v2 token：`scope` 必填、`ttlSec` 必须 `1..maxTokenTTLSec`（10 年）；`TokenID = hex(sha256(token))[:32]`，吊销集落在 `revoked-tokens.txt`。
- `share.get` 分页：`core.PaginateShareSnapshot(snap, after, limit)` 按扁平 entry 序号切页，翻页时每页都重新 `SnapshotFor`（页间 version 变化由客户端重拉）。

## 6. 传输落盘状态（`transfer`）

- 顺序路径：`.part` 字节数即续传偏移；`.part` > `size` 截断重置；`== size` 跳过取数直接校验；完成后整文件 sha256 校验，不符删 `.part`，一致后原子 rename。
- 分块路径：`.part` + `.part.state`（`{fileSha, size, chunkSize, chunkCount, bitmap}`）。状态缺失/元数据不匹配/`.part` 大小不等于 `size` → 删除 state、截断清空 `.part` 重来，**不信任 `.part` 文件大小**；位图更新走临时文件 → sync → 原子 rename。
- `ChunkFetcher`：默认并发 4、尝试上限 3；每次 `OpenChunk` 用 `io.LimitReader(rc, chunk.N+1)` 卡死上限，长度不符或 chunk sha256 不符判错；不可重试错误（`NOT_FOUND` / `UNAUTHORIZED` / `BAD_REQUEST` / `RANGE` / `UNSUPPORTED`）立即失败；全部 chunk 完成后整文件 sha256 校验再 rename；空文件显式写 0 字节再 rename。

## 7. 不变式

- 没有 `file_meta` / `file_providers` / `file_index` 三张表，没有双写，没有 sync 游标；`file_manifest` 不预留 signer/sig。
- 对外只暴露 `ShareSnapshot`，不暴露本地全量索引。
- 任意 chunk 访问都绑定 `(scope, fileSha)` 鉴权，不存在按裸 `chunk_sha` 的远程查询入口。