# 架构（1214）— 1 页速览

> 宪法：`约定.md`；模块签名：`docs/spec/modules.md`；线上帧：`docs/spec/wire.md`；数据：`docs/spec/data-model.md`；安全：`docs/spec/security.md`。

## 分层（固定 10 个模块，import 只向下）

```
L3 入口     cmd/p2pdrive（单二进制 wiring）   api（本地 HTTP+SSE）   web（sdk/panel/console）
L2 业务     rpc（drive 协议，4 方法）   library（合集+共享快照）   transfer（取数/保存）
L1 适配     blob（CAS+SQLite）   net（信令+打洞+流）   identity（Ed25519+token+准入）
L0 内核     core（类型+线上契约+错误码，只 import stdlib）
```

- 依赖门：`scripts/check-deps.sh`（CI 的 go job 跑）——只许低层 import；同层经消费方接口（如 `transfer.Source`、`blob.Store`）；`transfer` 不 import `rpc`；`net` 不 import 业务；`core` 只 stdlib。
- 一个二进制、一个进程：模块 = Go 包；`New(deps)` 构造函数注入；无包级全局变量、无 DI 框架 / 微服务 / 消息队列 / ORM。

## 一次请求的路径（`p2pdrive pull`）

```
cmd → identity.ParseInvite → net.Link.Dial（WS 信令 → ICE → quic）→ Session
    → rpc.Dial(hello/token) → ShareGet → transfer.FindEntry
    → transfer.Manager.Save(PeerSource) → rpc Client.BlobOpen(sha, off, n)
    → server: library.Allows(scope, sha) → blob.Open(sha, off, n) → 原始字节
    → .part 续传 → 整文件 sha256 校验 → 原子 rename
```

## 关键边界

- **共享面唯一**：对外只暴露 `ShareSnapshot`（`library.SnapshotFor(scope)`）；绝不暴露本地全量索引。
- **存储**：`storage/<sha[:2]>/<sha>` CAS + SQLite 单表 `blob`；没有双表、没有双写。
- **线上协议**：一条流一个请求，4 个方法 `hello / share.get / blob.open / ping`；只加不破（`x.<ns>.<method>` + `hello.caps`）。
- **传输**：三种承载同一 `net.Session/Stream` 契约：`quic` 默认、`hy2`（需 `-proto hy2 -bandwidth N`）、`classic` 回退；浏览器走 DataChannel + 9 字节帧复用。
- **身份与准入**：`secret`（PSK，OFFER 先验，错即 LEAVE）+ `share token`（HMAC 自包含）；默认只监听 `127.0.0.1`，非回环要 `adminToken`。

## 扩展点（只有 6 个 port，其余写死）

`net.Transport` · `transfer.Source` · `blob.Store` · `identity.Gate` · `events.Bus`（SSE） · RPC `x.*` 扩展方法

新需求先进外挂（实现某个 port 或调 `api`/`rpc`）；进核心必须删掉等价体量。更细的签名与文件清单见 `docs/spec/modules.md` §1–§10。