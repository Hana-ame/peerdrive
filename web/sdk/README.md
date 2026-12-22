# web/sdk — 零依赖浏览器消费端（ESM，无 npm 依赖）

职责：浏览器直连节点消费共享（invite → 信令 → WebRTC DataChannel → 9 字节帧复用 → 4 方法 RPC → 校验保存）。
不做什么：不引 PeerJS 库（只兼容其信令协议）、不建信令服务、不做上传/管理面（console 走 `api`）。

## 文件

| 文件 | 职责 |
|---|---|
| `index.js` | `connect(uri, opts) → Client`：`node` / `scope` / `hasCap()` / `supportsChunks` / `share()` / `open(path,{off})` / `save(path,{name,onProgress})` / `reconnect()` / `ping()` / `close()`；节点声明 `chunk.v1` 时 `open`/`save` 通过 manifest + 逐块 sha 校验读取，否则回退 `blob.open`；`ChunkBodyReader` 按 1 MiB 整块缓冲、校验通过才吐出，块级超时/截断/校验失败自动重试当前块（默认 3 次尝试）；`save` 整条连接断开时用原 invite 自动重连（默认 3 次）并从已完成块/字节续传，entry `sha`/`size` 变化抛 `ERR_ENTRY_CHANGED` |
| `invite.js` | `parseInvite('p2pdrive://<32hex>?s=&t=&d=')` → `{nodeId, signal, token, direct}` |
| `signal.js` | PeerJS 兼容 WS 子集：`OPEN/OFFER/ANSWER/CANDIDATE/HEARTBEAT/LEAVE/ERROR`；`buildSignalUrl()` |
| `rtc.js` | 浏览器做 offerer：`createDataChannel('ctl',{ordered:true})` → OFFER（metadata `p2pd/1;proto=classic`）→ ANSWER → DC open → `ctlHandshake()`（先发 `{"type":"init","proto":"classic"}`，等节点回同形 init） |
| `mux.js` | 9 字节帧 `[type:1][streamID:4 BE][len:4 BE]`（OPEN=1 DATA=2 CLOSE=3 PING=4 PONG=5 RST=6，与 `net/mux.go`/p2ptun `bridge.go` 同格式） |
| `rpc.js` | 核心 4 方法（`hello` / `share.get` / `blob.open` / `ping`）+ additive `x.chunk.manifest` / `x.chunk.open`（`chunk.v1`），一条流一个请求；4 字节大端长度 + JSON；`blob.open` / `x.chunk.open` 首帧后跟原始字节 |
| `sha256.js` | 增量 SHA-256（抄自 `Hana-ame/peerdrive@1f12b9e` `packages/peerdrive-core/src/sha256.js`） |
| `save.js` | `showSaveFilePicker` 流式写盘（sha 不符 `abort()`）；无 API 时 Blob 回退（校验后才下载） |
| `errors.js` | `SdkError{code,message}`：服务端码同 `core.ErrCode`，客户端码 `ERR_*` |

## 用法

```js
import { connect } from './sdk/index.js'
const c = await connect('p2pdrive://<nodeID>?s=wss%3A%2F%2F...&t=<token>', { onProgress: console.log })
const snap = await c.share()               // { version, collections:[{name, entries:[{path,sha,size}]}] }
const rs = await c.open('col/dir/a.bin')   // ReadableStream<Uint8Array>
await c.save('col/dir/a.bin', { name: 'a.bin', onProgress: (p) => {} }) // { bytes, shaOk:true }
c.close()
```

## 依赖 / 约束

- 只向下依赖浏览器原生 API：`WebSocket`、`RTCPeerConnection`、`ReadableStream`、`showSaveFilePicker`（可选）。
- 传输：DataChannel label `ctl`；DC open 后先做 `ctlHandshake()`（JSON init 协商），随后才是 9 字节 mux 帧。
- 不 import 任何第三方包；不碰 `web/console/`（Lane D）。
- wire 帧与 `docs/spec/wire.md` 字节级对齐；`net/mux.go` 的帧 type 数值须与 `mux.js` 的 `FRAME` 一致（1..6 = p2ptun `frameSyn..frameRst`）。

## 测试（CI-only：`node --test web/sdk`，本地不跑）

`*.test.mjs`：sha256 向量、invite 解析、mux 字节对拍、rpc 信封/流与 `x.chunk.*`、signal 伪 WS、rtc 伪 PC、save 双路径、client 端到端（伪服务端按 wire.md 应答，覆盖 chunk.v1 分块下载、断线重连续传、entry 变化失败与旧节点回退）、`panel.html` / `console-pages/index.html` 内联一致性。

注意：Node 22 的 `node --test web/sdk` 把目录参数当成单个测试文件（`node web/sdk`），所以 `package.json` 的 `"main"` 指向 `selftest.mjs`，由它动态 import 全部 `*.test.mjs`（新增测试文件自动纳入，不用改清单）。`panel.test.mjs` 里的 `SDK_ORDER` 检查只看 `.js`，不受影响。