# web/sdk — 零依赖浏览器消费端（ESM，无 npm 依赖）

职责：浏览器直连节点消费共享（invite → 信令 → WebRTC DataChannel → 9 字节帧复用 → RPC → 校验保存）。不引 PeerJS 库（只兼容其信令协议）、不建信令服务、不做上传/管理面（本地 console 走 `api`）。

## 文件

| 文件 | 职责 |
|---|---|
| `index.js` | `connect(uri, opts) → Client`：`node / scope / hasCap() / supportsChunks / share() / open(path,{off}) / save(path,{name,onProgress,resume}) / listPending() / exportPending(path) / deletePending(path) / ping() / close()`；节点声明 `chunk.v1` 且 `off=0` 时按 manifest + `x.chunk.open` 分块读取并逐块校验 sha256，否则回退 `blob.open`；`ChunkBodyReader` 按 1 MiB 整块缓冲，单块超时/截断/校验失败自动重试（默认 3 次）；P1a 断线自动重连（`reconnect()` / `ERR_ENTRY_CHANGED`） |
| `invite.js` | `parseInvite('p2pdrive://<32hex>?s=&t=&d=&p=')` → `{nodeId, signal, token, direct, proto}`（`proto` 来自 `p=`，小写，可空） |
| `signal.js` | PeerJS 兼容 WS 子集：`OPEN/OFFER/ANSWER/CANDIDATE/HEARTBEAT/LEAVE/ERROR` |
| `rtc.js` | 浏览器做 offerer，DataChannel `ctl`，OFFER metadata `p2pd/1;proto=classic`，`ctlHandshake()` 发 `{"type":"init","proto":"classic"}` |
| `mux.js` | 9 字节帧 `[type:1][streamID:4 BE][len:4 BE]`（1..6 = OPEN/DATA/CLOSE/PING/PONG/RST，与 `net/mux.go` 对齐） |
| `rpc.js` | 核心 4 方法 + `x.chunk.manifest` / `x.chunk.open`（`chunk.v1`）+ `share.get` 游标分页（`share.page.v1`，`SHARE_PAGE_CAP` / `SHARE_PAGE_DEFAULT = 512`）；4 字节大端长度 + JSON；数据帧后跟原始字节 |
| `sha256.js` | 增量 SHA-256 |
| `save.js` | `showSaveFilePicker` 流式写盘（sha 不符 `abort()`）；无 API 时 Blob 回退（校验后才下载） |
| `resume.js` | P1b 刷新续传（路线 A）：`createResumeStore`（Worker OPFS 同步句柄 `.part` + IndexedDB 元数据）、`stageToPart`（逐块/片段写入 + checkpoint + 整文件 sha256 校验）、`exportStaged`（FSA 流式拷贝或 Blob 回退，导出成功才清理暂存） |
| `errors.js` | `SdkError{code,message}`：服务端码同 `core.ErrCode`，客户端码 `ERR_*` |

## 用法

```js
import { connect } from './sdk/index.js'
const c = await connect('p2pdrive://<nodeID>?s=wss%3A%2F%2F...&t=<token>', { onProgress: console.log })
const snap = await c.share()
const rs = await c.open('col/dir/a.bin') // ReadableStream<Uint8Array>
await c.save('col/dir/a.bin', { name: 'a.bin', onProgress: (p) => {} })
c.close()
```

## 依赖 / 约束

- 只依赖浏览器原生 API：`WebSocket`、`RTCPeerConnection`、`ReadableStream`、`showSaveFilePicker`（可选）；刷新续传额外使用 `navigator.storage.getDirectory()`（OPFS）+ Worker `createSyncAccessHandle()` + IndexedDB，不支持时 `save()` 自动回退直接保存。
- 浏览器只能走 `classic`（DataChannel）；目标节点应以 `--proto classic` 启动。
- P1a（同页面断线重连）与 P1b（刷新续传，路线 A）均已在 `1214` 的 `web/sdk/` 实现，通过 `save(path,{resume:true})` + `listPending()/exportPending()` 使用刷新续传。路线 B（保存 `FileSystemFileHandle` 后 `keepExistingData` 续写）未实现。

## 测试（CI-only：`node --test web/sdk`，本地不跑）

`*.test.mjs` 覆盖 sha256 向量、invite（含 `p=`）、mux 字节对拍、rpc `x.chunk.*` 与 `share.get` 分页、signal/rtc 伪实现、save 双路径、client 端到端（chunk.v1 分块校验/篡改拒绝/UNSUPPORTED 回退）、P1a 断线重连续传、P1b 刷新续传/导出/暂存清理、`panel.html` 内联一致性。