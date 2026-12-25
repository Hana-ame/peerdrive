# p2pdrive CLI 用法与参数教程

> 对应 [`cmd/p2pdrive`](../cmd/p2pdrive/main.go)（分支 `1214`）。二进制构建：`go build -o p2pdrive ./cmd/p2pdrive`。
>
> 相关文档：[README](../README.md) · [管理台文档](web-console.md) · [api 模块说明](../api/README.md) · [web/console 源码](../web/console/index.html)

## 0. 先理解 2 个核心概念

| 命令 | 含义 | 改的是什么 |
|---|---|---|
| `ingest` | **把本地文件登记进某个合集（collection）**，建立 `文件路径 → sha256` 的条目（默认原地引用，不复制） | 本地 `blob.db` + `collections/<合集>.json` |
| `token` | **签发一张带 scope 和有效期的访问令牌，并生成邀请 URI** | 无持久化改动；用 `node.key` 派生的 HMAC 子密钥签发 v2 token |

简单记：

- **ingest = 入库**：把文件登记进本地索引（默认只记路径，不搬运文件），之后才能被访问。
- **token = 发门票**：生成 `p2pdrive://...` 邀请链接，链接里的 token scope 直接决定远端能看哪个合集/子目录、到什么时候过期；没有单独的“默认共享范围”配置。
- `serve` 才真正启动网络监听；`ingest` / `token` / `id` 都是本地操作，不需要 `serve` 在运行。

### 通用约定

- **storage 目录**：`--storage DIR`，默认 `$P2PDRIVE_STORAGE`，再默认 `~/.p2pdrive`。
- **合集名（collection）**：`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`，例如 `colA`、`media`、`docs-2026`。
- **条目路径（entry path）**：合集内相对路径，使用 `/` 分隔；不能以 `/` 开头或结尾、不能含 `..`、不能含 `//`、不能含 Windows 非法字符或保留名；例如 `movies/movie.mkv`、`dir/a.txt`。
- **sha256**：64 位小写 hex；相同内容自动去重。
- **默认原地引用**：`ingest` 只登记文件规范绝对路径和 size/mtime，不复制进 `blobs/`；同时生成 `FileManifest`（1 MiB 固定分块，每块记 `{idx, off, n, chunk_sha}`，不额外复制字节）；只有显式 `--copy` 才把字节按块复制进 CAS。
- **分块兼容**：`blob.open` / 浏览器预览 / `pull` / `ls` 的用法不变；分块信息可通过 `manifest` 与 `segments` 子命令查看。
- **flag 位置**：flag 可以写在位置参数前或后，例如 `p2pdrive ingest a.bin --collection colA` 与 `p2pdrive ingest --collection colA a.bin` 等价（`--` 后的内容按位置参数处理）。
- **退出码**：`0` 成功；`1` 运行错误（文件、网络、校验等）；`2` 用法错误（缺参数、非法 flag 等）。每个子命令支持 `--help`。

---

## 1. `p2pdrive serve` —— 启动节点

启动本地 HTTP API + [管理台](web-console.md) + RPC 服务 + P2P 监听。

```bash
p2pdrive serve [flags]
```

| 参数 | 默认值 | 说明 |
|---|---|---|
| `--storage DIR` | `$P2PDRIVE_STORAGE` 或 `~/.p2pdrive` | 节点存储目录，包含 `node.key`、`blob.db`、`blobs/`、`collections/` |
| `--api ADDR` | `$P2PDRIVE_API` 或 `127.0.0.1:7460` | 本地 HTTP API + 管理台监听地址；默认仅回环 |
| `--signal URL` | `$P2PDRIVE_SIGNAL` 或 `wss://0.peerjs.com`（公共 PeerJS） | PeerJS 兼容的 WebSocket 信令地址；`--signal ""` 表示禁用信令，只支持直连（`quic`/`hy2`） |
| `--proto NAME` | `$P2PDRIVE_PROTO` 或 `quic` | 传输协议：`quic`（默认，CLI/native 推荐）、`hy2`（弱网，需配 `--bandwidth`）、`classic`（浏览器 WebRTC DataChannel 兼容） |
| `--bandwidth N` | `0` | `hy2` 的带宽（Mbps）；`--proto hy2` 时必须 `> 0` |
| `--listen ADDR` | `:0` | `quic`/`hy2` 的直连 UDP 监听地址；`classic` 不使用直连监听 |
| `--max-peers N` | `16` | 最大并发 peer 会话数 |
| `--secret S` | `$P2PDRIVE_SECRET` 或空 | 节点级 PSK；设置后 `quic`/`hy2` 对端需使用相同 secret。`ls`/`pull` 同名参数与之对应，连接启用 PSK 的节点时需提供相同值 |
| `--admin-token T` | `$P2PDRIVE_ADMIN_TOKEN` 或空 | 本地 API 管理员 token；为空时仅允许回环访问，API 监听非回环地址必须设置 |
| `--stun LIST` | 空 | 逗号分隔的 STUN URI 列表（`stun:host:port`，例如 `stun:stun.example.com:3478`）；空使用内置公共 STUN 列表；格式非法的条目会被忽略。当前 ICE 仅配置 STUN，没有 TURN 中转支持 |

补充：

- API 与管理台共用同一个监听地址，默认在 `http://127.0.0.1:7460`：`/api/*` 是本地 API，`/` 是[管理台](web-console.md)。管理台静态资源已通过 `go:embed` 内嵌进二进制（[`web/console`](../web/console/index.html)），无需依赖工作目录下的文件；旧的 `/console/` 会重定向到 `/`。
- 设置 `--admin-token` 后，浏览器第一次打开 `/` 会显示 admin token 登录框；登录成功后服务端下发 HttpOnly 的 `pd_admin` cookie，页面和 `/api/events` SSE 都靠 cookie 鉴权，token 不需要放进 URL。
- 也可以直接打开 `http://127.0.0.1:7460/#token=<admin-token>` 自动登录：token 放在 URL fragment 里，不会随请求发送到服务端；页面读取后立刻从地址栏移除。旧写法 `?token=<admin-token>` 仍兼容，但会出现在请求行/访问日志里，优先用 `#token=`。详见[管理台登录与鉴权](web-console.md)。
- 监听非回环地址（如 `0.0.0.0:7460`）时必须设置 `--admin-token`，否则 `serve` 直接拒绝启动；未设置 token 时管理台和 API 都只允许回环访问。
- 浏览器端（`web/panel/panel.html`）只能走 `classic`，所以给浏览器供文件的节点用 `p2pdrive serve --proto classic`；CLI 互传用默认 `quic`。
- 默认信令是公共 PeerJS（`wss://0.peerjs.com`，客户端自动拼 `/peerjs?key=peerjs...`）；信令只交换连接信息，文件数据仍走 P2P。公共云无 SLA 且与他人共享，正式使用可 `--signal` 或 `P2PDRIVE_SIGNAL` 换自建 PeerServer；隐私敏感场景可用 `--signal ""` 关闭信令（仅直连）。
- ICE 目前只配置 STUN（上方 `--stun`），没有 TURN 中转；真实公网 NAT 穿透未做端到端验证。
- `serve` 收到 Ctrl+C 后优雅关闭。
- 数据面身份绑定：`serve` 用 `<storage>/node.key` 签一张 Ed25519 自签 TLS 证书（`quic`/`hy2`），对端拨号时从证书公钥重算 nodeID 比对；`classic` 在 ctl 握手 init 里带 Ed25519 对 DTLS 指纹的签名。`/api/node` 与 `/api/share/token` 生成的 invite 会写入 `p=<本节点 --proto>`。
- `POST /api/share/token` 要求显式 `scope`（非空且合集存在）和 `ttlSec`（`1..315360000`，不能为 0）；`POST /api/share/token/revoke` 按 token 原文立即吊销（吊销集持久化在 `<storage>/revoked-tokens.txt`，重启后仍生效）。
- API 的 `P2PDRIVE_PULL_PROTO` 环境变量可选，用于 `/api/transfers` 远端拉取默认协议；为空时按被拉取 invite 的 `p=`，没有则先 `quic` 再 `classic`。

```bash
# CLI 互传（quic）
p2pdrive serve --storage ./nodeA --proto quic

# 浏览器客户端（classic）
p2pdrive serve --storage ./nodeA --proto classic --api 127.0.0.1:7460

# 弱网 hy2（显式指定带宽）
p2pdrive serve --storage ./nodeA --proto hy2 --bandwidth 50

# 非回环 API（必须带 admin token）
p2pdrive serve --storage ./nodeA --api 0.0.0.0:7460 --admin-token 'change-me'
```

---

## 2. `p2pdrive id` —— 查看节点身份

```bash
p2pdrive id [--signal URL] [--proto NAME] [--storage DIR]
```

- 首次运行会在 `<storage>/node.key` 创建 Ed25519 节点密钥。
- 输出 `nodeID` 和一个不带 token 的邀请 URI；`s` 参数默认取公共 PeerJS（`$P2PDRIVE_SIGNAL` 可覆盖），`--signal ""` 可省略 `s`；`--proto` 非空时写入 `p=`（提示调用方这个节点用该协议监听）。

| 参数 | 默认值 | 说明 |
|---|---|---|
| `--signal URL` | `$P2PDRIVE_SIGNAL` 或 `wss://0.peerjs.com` | 写入邀请 URI 的信令地址；`--signal ""` 表示不写 `s` |
| `--proto NAME` | 空 | 写入邀请 URI 的 `p=`：`quic`/`hy2`/`classic`；空表示省略（接收端按 `quic → classic` 回退）；非法值退出码 2 |
| `--storage DIR` | `$P2PDRIVE_STORAGE` 或 `~/.p2pdrive` | 节点存储目录 |

```bash
p2pdrive id --storage ./nodeA
# nodeID: <32hex>
# invite: p2pdrive://<nodeID>?s=wss://...
```

---

## 3. `p2pdrive ingest` —— 文件入库

```bash
p2pdrive ingest <file> --collection NAME [--path PATH] [--copy] [--storage DIR]
```

把本地文件登记进合集；合集不存在会自动创建；同合集同 `--path` 再次 ingest 会替换对应条目。**默认原地引用，不复制文件**；只有显式加 `--copy` 才把字节复制进 CAS。

| 参数 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `<file>` | 是 | — | 本地文件路径，必须存在且为普通文件 |
| `--collection NAME` | 是 | — | 目标合集名，满足 `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` |
| `--path PATH` | 否 | `<file>` 的 basename | 合集内条目路径，例如 `movies/movie.mkv`；需通过路径安全校验 |
| `--copy` | 否 | `false` | 显式按 1 MiB 分块把字节复制进 chunk CAS（`blobs/<chunk_sha[:2]>/<chunk_sha>`），不保留外部路径依赖 |
| `--ref` | 否 | `true` | 兼容旧参数：原地引用（默认行为）；`--ref=false` 等价于 `--copy` |
| `--storage DIR` | 否 | 通用默认值 | 节点存储目录 |

两种模式（**都会生成分块 manifest**；分块大小固定 `core.ChunkSize = 1 MiB`，空文件 `chunk_count=0`）：

- **默认（原地引用 / 零拷贝）**：单遍流式计算完整 sha256 和每块 sha256，把规范绝对路径 + size/mtime 登记进 `blob.db`，并写 `file_manifest` / `file_chunk`，不复制文件。输出：
  ```text
  ingested <collection>/<path> sha=<64hex> size=<bytes> mode=ref
  ```
  外部引用规则：
  - 只有成功写入 `blob.db` 的文件才能通过 `Open` / `Stat` / `Has` 访问；未登记的外部路径不会暴露，按 NOT_FOUND（404）处理。
  - 外部文件被修改（size 或 mtime 变化）或被删除后，读取会返回 NOT_FOUND；需要重新执行 `ingest <file> ...`，生成新的 sha 并替换同路径 Entry。
  - 外部文件需要是普通文件；路径在登记时解析为规范绝对路径（会解析 symlink）。
  - 若同一内容已经存在 CAS 副本，CAS 优先；默认引用不会覆盖已有 CAS 记录。
- **显式复制（加 `--copy`）**：按 1 MiB 切块写 chunk CAS（`blobs/<chunk_sha[:2]>/<chunk_sha>`）并写 manifest；空文件不写块。输出：
  ```text
  ingested <collection>/<path> sha=<64hex> size=<bytes> mode=copy
  ```
- 两种模式都可用 `p2pdrive manifest <file_sha>` 查看分块清单；`--copy` 的 chunk 文件数 = `chunkCount`（相同块会去重）。

示例：

```bash
# 默认：原地引用（零拷贝，文件留在原处）
p2pdrive ingest ./movie.mkv --storage ./nodeA --collection media --path movies/movie.mkv
# ingested media/movies/movie.mkv sha=... size=... mode=ref

# 显式复制进 CAS（例如源文件之后要拔掉移动硬盘）
p2pdrive ingest ./movie.mkv --storage ./nodeA --collection media --path movies/movie.mkv --copy
# ingested media/movies/movie.mkv sha=... size=... mode=copy

# 不写 --path，默认使用文件名（a.txt）
p2pdrive ingest ./a.txt --storage ./nodeA --collection docs
```

注意：`--collection` 名和 `--path` 会在计算哈希前校验，避免大文件算完才发现参数非法。

---

## 4. `p2pdrive token` —— 签发 share token 和邀请 URI

```bash
p2pdrive token --scope <scope> [--ttl DURATION] [--signal URL] [--proto NAME] [--direct HOST:PORT ...] [--storage DIR]
```

用 `<storage>/node.key` 签发 v2 自包含 HMAC token（HMAC 子密钥从 seed 派生，与 Ed25519 签名密钥分离），并输出 token 和 `p2pdrive://` 邀请链接。

| 参数 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `--scope SCOPE` | 是 | — | 远程可见范围：`col`、`col/prefix` 或 `all`；例如 `media`、`media/movies` |
| `--ttl DURATION` | 否 | `24h` | Go duration 语法（`30m`、`24h`、`168h`）；**必须 > 0**（`<= 0` 退出码 2，不再签发永不过期 token） |
| `--signal URL` | 否 | `$P2PDRIVE_SIGNAL` 或 `wss://0.peerjs.com`（公共 PeerJS） | 写入邀请 URI 的 `s` 参数；`--signal ""` 省略 `s`；也可在远端用 `--signal` 覆盖 |
| `--proto NAME` | 否 | `$P2PDRIVE_PROTO` 或空 | 写入邀请 URI 的 `p=`（节点监听的协议：`quic`/`hy2`/`classic`）；空省略；非法值退出码 2 |
| `--direct HOST:PORT` | 否 | 无 | 写入 `d=` 直连地址，可重复 |
| `--storage DIR` | 否 | 通用默认值 | 节点存储目录（决定使用哪把 `node.key`） |

输出：

```text
token: <v2.xxx.yyy>
invite: p2pdrive://<nodeID>?s=<signal>&t=<token>&p=<proto>
```

邀请 URI 字段：

- `p2pdrive://<nodeID>?s=<signal>&t=<token>&d=<host:port>&p=<proto>`
- `s` 信令地址；`t` share token；`d` 可选直连地址（可重复）；`p` 可选，节点监听的传输协议（`quic`/`hy2`/`classic`），缺省视作 `quic`
- CLI `token` 只生成 `s`（如果有）、`t`、`p`（如果 `--proto`/`$P2PDRIVE_PROTO` 非空）与 `d`；运行中的节点通过 API `/api/node` 或 `/api/share/token` 生成的 invite 会自动带 `p=<serve --proto>` 和可用直连地址
- CLI `token` 不需要 `serve` 在跑；节点重启后同一 `node.key` 仍可校验该 token
- 吊销：`POST /api/share/token/revoke` `{"token":"<token>"}` 立即作废（返回 204），之后该 token 的 hello 一律 `UNAUTHORIZED`，吊销集写 `<storage>/revoked-tokens.txt` 重启仍生效
- 不要把 token 当作长期密码：它是 bearer 凭证，泄露后可按 scope 访问，建议使用最小 scope 和较短 TTL

```bash
# 整个 media 合集，24 小时有效
p2pdrive token --storage ./nodeA --scope media --ttl 24h

# 只分享 media/movies 子目录，7 天有效，并告诉对端本节点用 classic
p2pdrive token --storage ./nodeA --scope media/movies --ttl 168h --proto classic
```

---

## 5. `p2pdrive ls` —— 查看远端共享清单

```bash
p2pdrive ls <invite-uri> [--json] [--proto quic|hy2|classic] [--signal URL] [--secret S]
```

连上远端节点，打印当前 token scope 对应的 `ShareSnapshot`。

| 参数 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `<invite-uri>` | 是 | — | `p2pdrive://...` 邀请 URI |
| `--json` | 否 | `false` | 输出 `{"snapshot": {...}}` 格式的 JSON |
| `--proto NAME` | 否 | `$P2PDRIVE_PROTO` 或空 | 传输协议；空时用 invite 的 `p=`，都没有则先 `quic` 失败再回退 `classic`（显式指定时只用该协议） |
| `--signal URL` | 否 | 空 | 覆盖邀请 URI 中的 `s` 信令地址 |
| `--secret S` | 否 | `$P2PDRIVE_SECRET` 或空 | 节点级 PSK；连接启用 `--secret` 的 `quic` / `hy2` 节点时需与对端一致；`classic` 不使用该密钥 |

人类可读输出每行：

```text
<collection>/<entrypath>\t<size>\t<sha256>
```

`--json` 输出示例：

```json
{
  "snapshot": {
    "version": "<16hex>",
    "collections": [
      {
        "name": "media",
        "entries": [
          {"path": "movies/movie.mkv", "sha": "<64hex>", "size": 4294967296}
        ]
      }
    ]
  }
}
```

```bash
p2pdrive ls 'p2pdrive://...' --proto quic
p2pdrive ls 'p2pdrive://...' --proto classic --json
p2pdrive ls 'p2pdrive://...' --signal wss://other-broker.example/peerjs
```

---

## 6. `p2pdrive pull` —— 拉取条目并保存

```bash
p2pdrive pull <invite-uri> <collection/entrypath> --out DIR [--proto quic|hy2|classic] [--signal URL] [--secret S]
```

根据邀请 URI 从远端拉取一个条目，做 `.part` 断点续传、整文件 sha256 校验和原子改名。

| 参数 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `<invite-uri>` | 是 | — | `p2pdrive://...` 邀请 URI |
| `<collection/entrypath>` | 是 | — | 条目路径，格式为 `合集名/合集内路径`，例如 `media/movies/movie.mkv`；可用 `ls` 查询 |
| `--out DIR` | 否 | `.` | 落盘目录；实际文件保存到 `<out>/<collection>/<entry.Path>`，与显示的条目路径一致，例如 `--out ./dl` 保存 `media/movies/movie.mkv` 到 `./dl/media/movies/movie.mkv` |
| `--proto NAME` | 否 | `$P2PDRIVE_PROTO` 或空 | 传输协议；空时用 invite 的 `p=`，都没有则先 `quic` 失败再回退 `classic`（显式指定时只用该协议） |
| `--signal URL` | 否 | 空 | 覆盖邀请 URI 中的 `s` 信令地址 |
| `--secret S` | 否 | `$P2PDRIVE_SECRET` 或空 | 节点级 PSK；连接启用 `--secret` 的 `quic` / `hy2` 节点时需与对端一致；`classic` 不使用该密钥 |

行为：

- 进度输出到 stderr（`done/size bytes`）；成功 stdout 输出 `done <bytes> bytes sha=ok`。
- 顺序路径（`blob.open` 回退）已存在 `.part` 时从已有字节续传；分块路径同时依赖 `.part` 与 `.part.state` 位图，`.part` 存在但 state 缺失/不匹配时会清空重来。全量收完后校验整文件 sha256，不符会失败并删 `.part`。
- 落盘路径经过 `SafeDest` 校验，拒绝路径穿越和已存在父目录的 symlink。
- 失败时返回退出码 `1`，具体错误在 stderr。

```bash
p2pdrive pull 'p2pdrive://...' media/movies/movie.mkv --out ./download --proto quic
# done 4294967296 bytes sha=ok
# 保存到 ./download/media/movies/movie.mkv

# 浏览器兼容（服务端 classic）
p2pdrive pull 'p2pdrive://...' media/movies/movie.mkv --out ./download --proto classic

# 中断后重跑相同命令继续 .part 续传（分块路径同时依赖 .part.state 位图）
p2pdrive pull 'p2pdrive://...' media/movies/movie.mkv --out ./download
```

---

## 7. `p2pdrive manifest` —— 查看文件分块清单

```bash
p2pdrive manifest <file_sha> [--json] [--storage DIR]
```

读取本地 `blob.db` 中的 `file_manifest` / `file_chunk`，打印某个完整文件 sha256 的 1 MiB 分块清单（不联网、不需要 `serve`）。

| 参数 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `<file_sha>` | 是 | — | 完整文件的 64 位小写 sha256（`ingest` 输出里的 `sha=`，或 `ls` 里的 entry sha） |
| `--json` | 否 | `false` | 输出完整 `FileManifest` JSON（含 `chunks` 数组） |
| `--storage DIR` | 否 | 通用默认值 | 节点存储目录 |

普通输出：

```text
file <file_sha> size=<bytes> chunkSize=1048576 chunks=<n>
<idx>\t<off>\t<n>\t<chunk_sha>
...
```

- 空文件：`chunks=0`，不打印 chunk 行。
- 外部引用文件（默认 ingest）源文件被修改/删除后会返回错误（NOT_FOUND），不会打印过期清单。
- 旧整文件 blob 没有 manifest 行时，虚拟显示单个 chunk（`idx=0, off=0, n=size, sha=<file_sha>`）。
- `--json` 输出的 `chunks` 字段为 `[{"i":0,"off":0,"n":1048576,"sha":"..."}, ...]`。

```bash
p2pdrive manifest <file_sha> --storage ./nodeA
p2pdrive manifest <file_sha> --json --storage ./nodeA
```

---

## 8. `p2pdrive segments` —— 按 chunk sha 反查文件片段

```bash
p2pdrive segments <chunk_sha> [--storage DIR]
```

通过 `file_chunk_sha` 索引查询某个 chunk sha 出现在哪些文件的哪些片段；纯本地只读查询，不经过网络，也没有远端 RPC 按裸 chunk sha 查询的入口（防跨 scope 探测）。

| 参数 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `<chunk_sha>` | 是 | — | 片段 sha256（来自 `manifest` 输出第 4 列或 `--json` 的 `chunks[].sha`） |
| `--storage DIR` | 否 | 通用默认值 | 节点存储目录 |

输出每行：

```text
<file_sha>\t<idx>\t<off>\t<n>
```

例如同一块内容出现在多个文件里会输出多行；没有任何命中则正常退出（退出码 0，无输出）。非法 sha 返回退出码 1。

```bash
p2pdrive segments <chunk_sha> --storage ./nodeA
```

---

## 9. 端点、环境变量与常见流程

### 环境变量

| 变量 | 使用命令 | 说明 |
|---|---|---|
| `P2PDRIVE_STORAGE` | `serve/id/ingest/token/manifest/segments` | 默认 storage 目录 |
| `P2PDRIVE_API` | `serve` | 默认 API 监听地址 |
| `P2PDRIVE_SIGNAL` | `serve/token/id` | 覆盖默认信令地址（默认 `wss://0.peerjs.com`，公共 PeerJS） |
| `P2PDRIVE_PROTO` | `serve/token/id/ls/pull` | 默认传输协议（`token`/`id` 写入 invite `p=`；`ls`/`pull` 显式覆盖用） |
| `P2PDRIVE_SECRET` | `serve/ls/pull` | 节点级 PSK |
| `P2PDRIVE_ADMIN_TOKEN` | `serve` | API 管理员 token |
| `P2PDRIVE_PULL_PROTO` | `serve` | API `/api/transfers` 远端拉取默认协议；空时用 invite `p=`，否则 `quic → classic` 回退 |

### 完整例子：节点 A 分享给节点 B

```bash
# 终端 1：节点 A 启动（CLI 互传用 quic；若给浏览器用 classic）
p2pdrive serve --storage ./nodeA --proto quic

# 终端 2：节点 A 入库、签发邀请
p2pdrive ingest ./movie.mkv --storage ./nodeA --collection media --path movies/movie.mkv
INVITE="$(p2pdrive token --storage ./nodeA --scope media --ttl 24h | sed -n 's/^invite: //p')"

# 节点 B：查看并拉取
p2pdrive ls "$INVITE" --proto quic
p2pdrive pull "$INVITE" media/movies/movie.mkv --out ./download --proto quic
```

### 完整例子：节点 A 分享给浏览器（classic）

```bash
# 节点 A 用 classic 监听，浏览器 panel 只能走 classic
p2pdrive serve --storage ./nodeA --proto classic --api 127.0.0.1:7460

p2pdrive ingest ./photo.jpg --storage ./nodeA --collection pics --path 2026/photo.jpg
p2pdrive token --storage ./nodeA --scope pics --ttl 2h
# 把 invite URI 给 web/panel/panel.html（或通过 http://127.0.0.1:7460/ 管理台签发/复制 invite，见 web-console.md）
```

### 关于零拷贝引用（默认行为）

```bash
p2pdrive ingest /mnt/nas/movie.mkv --storage ./nodeA --collection media --path movies/movie.mkv
```

默认只把规范绝对路径 + size/mtime 写入 `blob.db`，并生成分块 manifest，文件留在原地，不产生副本；`--ref` 仍可写，但已是默认行为。之后 `token`、`ls`、`pull`、浏览器下载流程完全不变；服务端从原始外部路径读取字节（`blob.open` 对 chunked 文件透明拼装）。外部文件变更或删除后该条目会 404；重新执行同样的 `ingest` 可刷新 sha、分块 manifest 和 Entry。如果希望节点不依赖源文件，加 `--copy` 按 1 MiB 分块复制进 CAS。`serve` 的 `node.caps` 会声明 `chunk.v1`；对端声明 `chunk.v1` 时，CLI `pull` 与本地管理台传输优先调用 `x.chunk.manifest` / `x.chunk.open` 走 `transfer.ChunkFetcher` 并发分块下载与 `.part.state` 位图续传；旧节点或取不到 manifest 时自动回退 `blob.open` 顺序续传。多源调度仍留给未来独立 repo。