# ADR-003：MVP-1 节点原生分块（chunking）

- 状态：已实施（分支 `1214`，2026-12-23；后续 native `pull` / 管理台 / Web SDK 接入已合入）
- 日期：2026-12-23
- 范围：本仓节点、CLI 与 Web SDK；不含分享站 / seed / cache / 搜索 / 审核 / 激励，也不实现多源调度器本身。

## 背景

`1214` 已有 scope（合集/前缀）+ `Entry{path, sha, size}` + 4 个核心 RPC。MVP-1 需要：

1. 保留 scope 作为“文件夹”语义，可直接下载整个 scope；
2. 文件按固定大小切块，支持 `chunk_sha ↔ 文件片段` 映射；
3. 旧客户端 / 浏览器 / `pull` 不感知分块即可工作；
4. 为未来独立 repo 的多源调度预留协议与 `transfer` 接口。

## 决策

### 1. 协议保持 v1，只做 additive 扩展

- `core.ProtocolVersion` 仍为 `1`；核心 4 方法 `hello / share.get / blob.open / ping` 与 `ShareSnapshot` 结构不变。
- 新增 `hello.caps` 能力位 `core.ChunkCaps = "chunk.v1"`：仅当注入的 `rpc.Store` 实现可选 `rpc.ChunkStore` 时由 `rpc.NewServer` 自动追加；`cmd/p2pdrive serve` 的 `/api/node` 也声明它。
- 新增扩展方法：
  - `x.chunk.manifest`：`{fileSha, after?, limit?}` 分页返回 `{fileSha, size, chunkSize, chunkCount, chunks, next}`，默认 256 条、最大 1024 条，单帧不超 `core.MaxMsg`。
  - `x.chunk.open`：`{fileSha, idx}`，先 `Library.Allows(scope, fileSha)`，响应 header `{fileSha, idx, sha, size}` 后跟 `size` 字节原始数据。
  - 不提供按裸 `chunk_sha` 查询入口：鉴权绑定 `(scope, fileSha)`，避免跨 scope 探测。

### 2. 存储：manifest 为唯一规范模型

- 固定 `core.ChunkSize = 1 MiB`；`file_sha` 是完整文件 sha256，`chunk_sha` 是片段 sha256；空文件 `size=0, chunk_count=0`，无 `file_chunk` 行。
- `blob.db` 保留 `blob` 表存 chunk/外部引用；新增：
  - `file_manifest(file_sha PK, size, chunk_size, chunk_count, name, added_at, version)`
  - `file_chunk(file_sha, idx, off, n, chunk_sha, PRIMARY KEY(file_sha, idx))` + `file_chunk_sha` 索引
- 不存大段 JSON manifest；**不预留 `signer` / `sig` 列**，未来签名需求再 `ALTER TABLE`。
- 未正式部署：schema 直接最新，不写旧库迁移。

### 3. ingest 两种模式都生成 manifest

- **默认 ref（零拷贝）**：单遍流式计算完整 sha 与每块 sha，写外部引用 `blob` 行 + manifest，不写 `blobs/`；源文件缺失或 size/mtime 变化所有读取入口统一 `NOT_FOUND`（404），坏 ref 不回退 manifest。
- **`--copy`**：按 1 MiB 切块写 chunk CAS；chunk `blob` 行每 256 块一个短事务，全部落盘后用一个短事务写 manifest + `file_chunk`（SQLite 单连接，不在写大文件期间长期持锁）。
- CAS 优先：同内容已有 CAS / chunk manifest 时 `PutRef` 跳过外部引用登记；copy 写入清除同内容旧 `ext_path`。

### 4. 读取透明兼容

- `blob.open` 在节点内部按 manifest 拼 range；`Stat/Open/Has` 透明支持 chunked 文件。
- 旧整文件 blob（无 manifest 行）虚拟成单 chunk manifest（`idx=0, off=0, n=size, sha=file_sha`）；`openRange` 先尝试整文件路径，失败且非坏 ref 才走 manifest 拼装。
- `blob.OpenChunk` 优先读 chunk CAS；缺失时回退父文件外部引用的 range，并对同一 fd 校验 size/mtime。

### 5. `transfer.ChunkFetcher` 与接入

- `ChunkSource` 只要求 `OpenChunk(ctx, fileSha, idx)`；`ChunkProvider` 额外提供 `FetchManifest(ctx, fileSha)`；未来调度器可实现相同接口。
- 默认并发 4、每块尝试上限 3；区分可重试（网络/超时/临时 IO、哈希不匹配重试到上限）与不可重试（`NOT_FOUND`、`UNAUTHORIZED`、`BAD_REQUEST`、`RANGE`、`UNSUPPORTED`）。
- `.part` + `.part.state` 位图续传（`{fileSha, size, chunkSize, chunkCount, bitmap}`）：状态缺失/元数据不匹配/`.part` 大小不等于 `size` 时删除 state、截断清空 `.part` 重来，不信任 `.part` 文件大小；位图更新走“写临时文件 → sync → 原子 rename”。
- 每次 `OpenChunk` 用 `io.LimitReader(rc, chunk.N+1)` 卡死上限，长度必须等于 `N` 且 sha256 匹配；全部 chunk 完成后整文件 sha256 校验再 rename；空文件显式写 0 字节再 rename。
- `transfer.Manager` 的 `tryChunkSave` 在 `ChunkProviders` 返回的 manifest 与 entry 的 `sha/size` 匹配时走 `ChunkFetcher`，取不到或元数据不匹配时回退 `saveOne` 顺序续传（`ChunkFetcher.Fetch` 开始后失败则任务 failed）。CLI `pull` 与管理台传输（`peerRegistry`）已接入。
- Web SDK 在节点声明 `chunk.v1` 且 `off=0` 时通过 manifest + `x.chunk.open` 分块读取并逐块校验；`off>0`、旧节点或 `UNSUPPORTED` 回退 `blob.open`。Pages 分支增加同页面断线重连续传（P1a）。

## 不做什么（明确边界）

- 不加入 station / seed / cache / search / moderation / incentive。
- 不实现多源调度策略、不做跨节点签名、不升级协议 v2、不改 `ShareSnapshot` 结构。
- 不提供按裸 `chunk_sha` 的远程接口；`segments` 只是本地只读反查。

## 后果

- 旧客户端、`blob.open`、`pull` 无需感知分块即可读取新 ingest 的文件；新节点对旧整文件 blob 保持兼容。
- ref 模式仍零拷贝，但外部文件被修改后必须重新 ingest；这是有意的防脏字节语义。
- `ChunkFetcher` 与 `x.chunk.*` 为后续独立 repo 的多源调度提供稳定协议边界。