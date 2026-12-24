# 线上协议 v1（wire）— 1214

> 契约：`约定.md` §5；实现：`core`、`rpc/server.go`、`rpc/client.go`；承载：任意 `net.Stream`（quic / hy2 / classic / memnet）；**一条流一个请求**。

## 1. 帧

```
+----------------+-----------------------------+
| len: uint32 BE | payload: len 字节 UTF-8 JSON |
+----------------+-----------------------------+
```

- 4 字节**大端**长度前缀；`1 <= len <= 1 MiB`（`core.MaxMsg = 1<<20`）；`len == 0` 或超限 → `BAD_REQUEST`。
- 请求 / 响应首帧是 JSON；`blob.open` / `x.chunk.open` 成功后同一流直接跟原始数据（无长度帧）。
- 短读：帧读到一半 EOF → `io.ErrUnexpectedEOF`；帧边界处 EOF → `io.EOF`。
- 实现：`core.WriteMsg(w, v)` / `core.ReadMsg(r, &v)`。

### 请求

```json
{"v":1,"m":"blob.open","id":7,"p":{"sha":"<64hex>","off":0,"n":0}}
```

| 字段 | 类型 | 说明 |
|---|---|---|
| `v` | int | 必须 `1`（`core.ProtocolVersion`）；不匹配直接拒，不降级 |
| `m` | string | 核心方法 `hello` / `share.get` / `blob.open` / `ping`；扩展 `x.<ns>.<method>` |
| `id` | uint64 | 请求号（客户端自增） |
| `p` | object? | 方法入参；可省 = `{}` |

### 响应首帧

成功：无信封，`"ok":true` 与结果字段平铺：

```json
{"ok":true,"snapshot":{...}}
```

错误：

```json
{"ok":false,"code":"NOT_FOUND","msg":"..."}
```

`code` ∈ `BAD_REQUEST` `UNAUTHORIZED` `NOT_FOUND` `RANGE` `UNSUPPORTED` `INTERNAL`（`core.ErrCode`）。

## 2. 四个核心方法（v1 冻结，语义永不改）

| 方法 | 入参 `p` | 成功回包（`ok:true` 平铺） | 语义 |
|---|---|---|---|
| `hello` | `HelloParams{v, caps[], token?}` | `{"ok":true,"node":NodeInfo,"scope":"..."}` | 每条会话首流必须先 hello；`token` 换 `scope`（`"all"` 或 token 声明的 scope），无 token 时需合法 PSK OFFER auth；`v` 不匹配 / 帧非法等 → `UNSUPPORTED`，鉴权失败 → `UNAUTHORIZED` |
| `share.get` | `ShareGetParams{after?, limit?}`（可省 `{}`） | `{"ok":true,"snapshot":ShareSnapshot,"next"?: "..."}` | 当前 scope 的显式共享清单（带 `version`，客户端可缓存）。零值入参 = 整份快照（v1 行为，`next` 省略）；带 `after` 或 `limit` 时按 entry 游标分页，`next` 非空表示还有下一页，原样传给下一次 `after`（见 §5） |
| `blob.open` | `BlobOpenParams{sha, off?, n?}` | `BlobOpenHeader{sha,size,off,n}` + `n` 字节原始数据 | 任意 offset 读；`off` 缺省 0；`n<=0` = 到末尾；返回 `n = min(请求 n, Size-off)`；越界 → `RANGE`；不在 scope → `NOT_FOUND`；续传 = 换 `off` 重开流；chunked 文件在节点内部透明拼装 |
| `ping` | `{}` | `{"ok":true,"t":<unixnano>}` | 保活 / 测 RTT |

- `hello` 之前调用其它方法 → `UNAUTHORIZED`；重复 hello → `BAD_REQUEST`。
- `NodeInfo{nodeId: 32hex, proto: "quic"|"hy2"|"classic", caps: []}`；`rpc.NewServer` 默认 caps 为 `["sha256","range","share.page.v1"]`，注入的 `Store` 实现 `ChunkStore` 时追加 `chunk.v1`（`["sha256","range","chunk.v1","share.page.v1"]`）。
- `ShareSnapshot{version: 16hex, collections: [{name, entries: [{path, sha, size}]}]}`；`entries` 按 `path` 排序。
- 空 blob（`size == 0`）：`off == 0` → header `n:0`，0 字节数据；`off > 0` → `RANGE`。
- `blob.open` / `x.chunk.manifest` / `x.chunk.open` 的权限判断：不在当前 scope 的共享面 → `NOT_FOUND`；scope 本身非法 / 合集缺失 / 合集 JSON 损坏 → 保留原错误码（`BAD_REQUEST` / `NOT_FOUND` / `INTERNAL`），不一律吞成 `NOT_FOUND`。

## 3. 只加不破（additive-only）

- 新能力 = `x.<ns>.<method>` 扩展方法 + `hello.caps` 声明；核心 4 个方法语义永远不变。
- JSON 字段只加 optional；改冻结契约 → 升 `v2`。
- 浏览器面板走同一套方法；classic 承载经 9 字节多路复用帧（`net/mux.go` / `web/sdk/mux.js`）承载。

## 4. 分块扩展（仍是 v1，caps `chunk.v1`）

`ProtocolVersion` 保持 `1`。`rpc.NewServer` 在注入的 `Store` 实现可选 `rpc.ChunkStore`（`ManifestPage` / `OpenChunk`）时，向 `hello.caps` 默认 `["sha256","range","share.page.v1"]` 追加 `"chunk.v1"`；`cmd/p2pdrive serve` 的 `/api/node` 声明 `["sha256","range","chunk.v1","share.page.v1"]`。旧 fake / 不支持分块的节点不声明 `chunk.v1`，调用下面两个方法返回 `UNSUPPORTED`。

| 方法 | 入参 `p` | 成功回包 | 语义 |
|---|---|---|---|
| `x.chunk.manifest` | `ChunkManifestParams{fileSha, after?, limit?}` | `{"ok":true,"fileSha","size","chunkSize","chunkCount","chunks":[{"i","off","n","sha"}],"next"}` | 分页返回 manifest。先 `Library.Allows(scope, fileSha)`，否 → `NOT_FOUND`；`after` 起始索引（缺省 0），`limit` 缺省 256、最大 1024；`next` 是下一页起点，`next >= chunkCount` 表示结束；空文件 `chunkCount:0, chunks:[], next:0` |
| `x.chunk.open` | `ChunkOpenParams{fileSha, idx}` | header `{"ok":true,"fileSha","idx","sha","size"}` + `size` 字节原始数据 | 先 `Library.Allows(scope, fileSha)`，否 → `NOT_FOUND`；再按 `(fileSha, idx)` 打开 chunk，`idx` 越界/缺失 → `NOT_FOUND`；header 的 `sha`/`size` 必须等于 manifest 对应 chunk；不提供按裸 `chunk_sha` 查询的入口 |

- 两方法都要求先 `hello`；`x.chunk.manifest` 回包是单帧 JSON；`x.chunk.open` 与 `blob.open` 一样 header 后跟原始字节。
- 旧客户端只用 4 个核心方法即可；chunked 文件对 `blob.open` 透明；旧整文件 blob 的 manifest 虚拟为单 chunk（`idx=0, off=0, n=size, sha=file_sha`）。
- 客户端实现：`rpc.Client.ChunkManifest` / `FetchManifest`（自动分页并校验页间元数据一致）/ `OpenChunk` / `HasCap`；`transfer.ChunkFetcher` 消费 `OpenChunk`，默认并发 4、尝试上限 3。

## 5. share.get 游标分页（仍是 v1，caps `share.page.v1`）

`share.get` 本身不动（additive 可选入参 + 可选响应字段）；服务端总是声明 `core.SharePageCaps = "share.page.v1"`（分页是服务端内置能力，与 `Store` 无关）。

- 入参 `ShareGetParams{after?, limit?}`；`core.SharePageDefault = 512`，`core.SharePageMax = 2000`。缺省 `{}`（`after == ""` 且 `limit == 0`）走整份快照，旧服务端天然兼容。
- 游标 `after` = 已返回过的 entry 条数（十进制字符串）：把快照的合集按现有顺序、合集内 entry 按现有顺序拉平成一条序列，按 offset 切页；空串表示第一页；非法（非数字 / 负数 / 超过总条数）→ `BAD_REQUEST`。
- 响应 `ShareGetResult{snapshot, next?}`：`snapshot.version` 与整份一致；只含本页有 entry 的合集；跨页的合集在相邻两页各出现一次（客户端按合集名合并）；`next` 为空 / 省略表示已到末尾。
- 客户端 `rpc.Client.ShareGet()`：对端声明 `share.page.v1` 时自动循环分页（每页 `limit=SharePageDefault`）并按合集名合并 entries；页间 `version` 漂移则整体重拉（最多 3 次），游标不前进 → `INTERNAL`；旧服务端（无 cap）走整份。
- Web SDK `rpc.js` 的 `shareGet()` 同规则（`SHARE_PAGE_CAP` / `SHARE_PAGE_DEFAULT = 512`），页间 version 变化重试 ≤3 次，游标不前进抛 `ERR_PROTOCOL`。
- 分页只解决单帧 1 MiB 上限（`core.MaxMsg`）；网页端列表渲染上限/虚拟滚动不在协议层。