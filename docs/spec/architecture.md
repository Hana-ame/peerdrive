# 架构（1214）— 1 页速览

> 范围：`约定.md`；模块：`docs/spec/modules.md`；线上帧：`docs/spec/wire.md`；数据：`docs/spec/data-model.md`；安全：`docs/spec/security.md`。

## 分层（10 个模块，import 只向下）

```
L3 入口     cmd/p2pdrive（单二进制 wiring）  api（本地 HTTP+SSE+管理台）  web（sdk / panel / console；Pages 在独立分支）
L2 业务     rpc（drive 协议）  library（合集+共享快照）  transfer（取数/保存/分块下载）
L1 适配     blob（CAS+分块索引+外部引用）  net（信令+打洞+多路流）  identity（Ed25519+token+准入）
L0 内核     core（类型+线上契约+错误码，只 import stdlib）
```

- 依赖门：`scripts/check-deps.sh`（CI go job）——只许低层 import；同层经消费方接口；`transfer` 不 import `rpc`；`net` 不 import 业务；`core` 只 stdlib。
- 一个二进制、一个进程：模块 = Go 包；构造函数注入依赖；无包级全局状态、无 DI 框架 / 微服务 / 消息队列 / ORM。

## 一次 `p2pdrive pull` 的路径

```
cmd/p2pdrive
  → identity.ParseInvite（可带 p=<quic|hy2|classic>）
  → 按 --proto > invite p= > [quic, classic] 选协议：net.Link.Dial（PeerJS WS 信令 → ICE → quic/hy2/classic；
    quic/hy2 按节点 Ed25519 证书公钥 === nodeID 校验，classic 校验 ctl init 的 DTLS 指纹签名）→ Session
  → rpc.Dial（hello：token 换 scope + caps）
  → share.get（对端声明 share.page.v1 时自动翻页合并）→ transfer.FindEntry → SafeDest
  → transfer.Manager.Save
      ├─ 对端 HasCap("chunk.v1")：注入 ChunkProvider → tryChunkSave
      │    → x.chunk.manifest（分页拼完整 manifest）
      │    → ChunkFetcher：并发 4 路 x.chunk.open，逐块校验 sha256 + LimitReader(N+1)
      │    → .part + .part.state 位图续传 → 整文件 sha256 → 原子 rename
      └─ 取不到 manifest / 元数据不匹配 / 旧对端：回退 saveOne(PeerSource)
           → blob.open(sha, off, n) 顺序读取 → .part 续传 → 整文件 sha256 → 原子 rename

服务端鉴权点：
  rpc: Library.Allows(scope, fileSha) 为假 → NOT_FOUND；scope/合集配置错误保留原错误码
       （allow 集按 scope + 合集文件指纹缓存，命中时不读盘解析）
       x.chunk.manifest / x.chunk.open（按 (fileSha, idx)）或 blob.open（透明拼装）
  blob: 解析 CAS 或 blob.ext_path（同 fd 校验 size/mtime，变化 → NOT_FOUND）或 file_manifest 分块
```

## 关键边界

- **共享面唯一**：对外只返回 `ShareSnapshot`（`library.SnapshotFor(scope)`）；不暴露本地全量索引，不提供按裸 `chunk_sha` 查询的 RPC。
- **存储**：`blobs/<sha[:2]>/<sha>` CAS + SQLite `blob` / `file_manifest` / `file_chunk`；默认 `ref` 零拷贝外部引用，`--copy` 分块写 CAS；未登记/源文件变化 → 404。
- **线上协议**：一条流一个请求；核心 4 方法 `hello / share.get / blob.open / ping` 冻结；扩展 `x.chunk.manifest` / `x.chunk.open` + `hello.caps: "chunk.v1"`，`share.get` 可选 `after/limit` 游标分页 + `hello.caps: "share.page.v1"`，协议仍 v1。
- **传输**：`quic`（CLI 默认）、`hy2`（需 `--bandwidth`）、`classic`（浏览器 DataChannel，9 字节帧复用）；invite `p=` 记录节点监听协议，拨号端按「显式 --proto > invite p= > quic→classic」选协议；ICE 目前仅 STUN，无 TURN。
- **身份与准入**：Ed25519 `nodeID`（quic/hy2 用节点密钥签的 TLS 证书绑定、classic 用 DTLS 指纹签名绑定）+ 可选 PSK `secret` + HMAC share token（v2 派生密钥、有限 TTL、可单 token 吊销）+ 本地管理 API 默认 `127.0.0.1:7460`，非回环必须 `--admin-token`；P2P 直连 UDP 默认 `--listen :0`。
- **传输状态**：`transfer.Manager` 每任务 1 goroutine + 并发槽（默认 2）；顺序路径只认 `.part` 字节数续传；分块路径认 `.part.state` 位图，状态缺失/不匹配即清空重来。

更细的模块签名见 `docs/spec/modules.md`。