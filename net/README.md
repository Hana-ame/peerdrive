# net — 会话与多路流层（Lane A）

PeerJS 兼容 WS 信令 + pion/webrtc（DataChannel；native dialer 建 `"ctl"`，listener 接受首条）+ pion/ice 打洞 + 三种承载（quic / hy2 / classic）。
不含任何网盘语义：OFFER 准入只认 `Config.Authorize`（identity.Gate.CheckOffer）或退化的 `Config.Secret` 比对。

## 文件

| 文件 | 职责 |
|---|---|
| `iface.go` | D0 冻结的 `Stream Session Config DialOptions Event`（未改） |
| `link.go` | `Link`：`New/Start/Accept/Dial/Addr/Close`；信令注册+重连；OFFER 先验→ANSWER；ctl 协商；承载选择；`MaxPeers` 信号量；`OnEvent` 事件；直连 UDP 监听 |
| `session.go` | `ctlChannel`（ctl DataChannel 字节管/背压）、`ctlMsg`、`sdpState`、`rtcEntry`、`netConnStream` |
| `peerjs.go` | PeerJS 兼容 WS 客户端（OPEN/OFFER/ANSWER/CANDIDATE/LEAVE/HEARTBEAT），copied-from p2ptun@e4e516f |
| `ice.go` | `buildICEAgent`（STUN + host/srflx，含回环）、`icePacketConn`（`*ice.Conn` → `net.PacketConn`） |
| `mux.go` | classic 承载：9 字节帧 `[type:1][id:4][len:4][payload]`、`classicSession`/`classicStream` |
| `transport_quic.go` | quic-go 跑在 `icePacketConn` 上；TLS 1.3 自签；`ALPN = "p2pd-"+hex(sha256("p2pdrive-quic-alpn:"+secret))[:16]` |
| `transport_hy2.go` | hysteria core v2（Brutal = `Config.Bandwidth` Mbps）；每条流 = 一条 `Stream` |
| `netfix.go` | 本机网络指纹变化 → 信令重连（指数退避 1s→30s） |

## 会话建立

1. dialer 连 `/peerjs?key=peerjs&id=<PeerID>&token=<rand>` 等 `OPEN`，发 `OFFER{dst, payload:{type:"data", connectionId, metadata}}`；
2. `metadata = p2pd/1;proto=<p>[;auth=<hex>]`，`auth = hex(HMAC-SHA256(secret,"p2pdrive/offer/v1"))[:32]`（空 secret 不带 auth）；
3. listener：`Authorize(meta)` 失败 → 回 `LEAVE`、不建 PC、不打洞；通过 → 建 PC、回 `ANSWER`、互发 `CANDIDATE`；listener 接受对话框发来的首条 DataChannel（native dialer 建 `"ctl"`，浏览器可用自己的 label）；
4. dialer 先 `CreateDataChannel("ctl")` 再 offer；ctl 打开后互发 `{"type":"init","proto":"classic"}`（浏览器也用同一条 JSON init）与 `{"type":"cand"}`；
   proto 不一致（或 OFFER metadata 与 ctl 不一致）→ 回 `{"type":"error"}` 并关会话；
5. classic：ctl 直接当字节管跑 9 字节帧 mux；quic/hy2：pion/ice `Dial`/`Accept` → `icePacketConn` → quic-go / hysteria；
6. `Session` 就绪；入站会话进 `inbox` 由 `Accept` 取。

## classic mux 约定（web/sdk 的 mux.js 照此实现）

- 帧：`[type:1][streamID:4][len:4][payload]`，大端；`type`：1=OPEN、2=DATA、3=CLOSE、4=KEEPALIVE、5=KEEPALIVE_ACK、6=RESET。
- streamID：发起方（dialer / 浏览器）奇数 1,3,5…；接收方（listener / 节点）偶数 2,4,6…
- `CLOSE` 是半关（发方不再写，读方向继续到对端 CLOSE）；`RESET` 异常终止；单流 DATA ≤ 32 KiB；单会话 ≤ 256 条流。
- KEEPALIVE 每 15s 发（payload = 8 字节纳秒时间戳），对端回 KEEPALIVE_ACK；双方都回过 ACK 后 45s 无帧判死。
- 发送端在 DataChannel `BufferedAmount > 4 MiB` 时等 low-water（1 MiB）；只有 DATA 帧走背压。

## 约定 / 限制

- 两端 `-proto` 必须一致；`classic` 作为回退通路任何节点都接受（浏览器只能 DataChannel）。想让默认节点接浏览器，dialer 用 `proto=classic`。
- proto=quic/hy2 用 `Config.Secret` 派生 ALPN / hy2 Auth；listener 用 `Config.Secret`，dialer 用 `DialOptions.Secret`（空则 Config.Secret）。
- `DialOptions.Direct` / `Link.Addr()`：`Config.ListenAddr`（默认 `:0`）上的免信令直连 UDP 监听，只支持 quic（hy2 为单会话监听）；classic 无直连。
- 依赖（go.mod 由 Integrator 加，见 `[api-change]`）：gorilla/websocket、pion/ice/v4、pion/stun/v3、pion/webrtc/v4、quic-go、apernet/hysteria/core/v2。
- 合约测试：`go test ./net/`（本机起假信令 broker）；`-short` 跳 hy2。`TestLinkContract` 跑 classic/quic(/hy2) 各 2 条流 × 1 MiB 双向；`TestLinkProtoMismatch`、`TestLinkWrongSecret`、`TestLinkDirectQuic`。