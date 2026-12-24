# net — 会话与多路流层

PeerJS 兼容 WS 信令 → pion/ice 打洞 → WebRTC DataChannel（classic）或 ICE UDP 上的 QUIC / hy2。不含网盘语义：OFFER 准入只认 `Config.Authorize`（identity.Gate.CheckOffer）或退化的 `Config.Secret` 比对。

## 文件

| 文件 | 职责 |
|---|---|
| `iface.go` | `Stream` / `Session` / `Config`（含 `Cert *tls.Certificate` 节点身份证书） / `DialOptions` / `Event` |
| `link.go` | `Link`：`New/Start/Accept/Dial/Addr/Close`；信令注册+重连；OFFER→ANSWER；ctl 协商；承载选择；`MaxPeers`；直连 UDP 监听 |
| `identity.go` | 身份绑定：`Config.Cert` 的 Ed25519 自签证书；`VerifyPeerCertificate` 由证书公钥重算 nodeID 比对；classic ctl init `{id,pk,fp,sig}` 校验 |
| `session.go` | `ctlChannel`、`sdpState`、`rtcEntry`、`netConnStream` |
| `peerjs.go` | PeerJS 兼容 WS 客户端（OPEN/OFFER/ANSWER/CANDIDATE/LEAVE/HEARTBEAT） |
| `ice.go` | `buildICEAgent`（STUN + host/srflx）与 `icePacketConn`（`*ice.Conn` → `net.PacketConn`） |
| `mux.go` | classic 9 字节帧 mux（`[type:1][id:4][len:4][payload]`）与 stream 管理 |
| `transport_quic.go` | quic-go over `icePacketConn`，TLS 1.3 用 `Config.Cert`（节点 Ed25519 自签证书），客户端校验对端 nodeID，ALPN 由 secret 派生 |
| `transport_hy2.go` | hysteria core v2（Brutal = `Config.Bandwidth` Mbps） |
| `netfix.go` | 本机网络指纹变化 → 信令重连（退避 1s→30s） |

## 会话建立

1. dialer 连 `/peerjs?key=peerjs&id=<PeerID>&token=<rand>` 等 `OPEN`，发 `OFFER`；
2. `metadata = p2pd/1;proto=<p>[;auth=<hex>]`，`auth = hex(HMAC-SHA256(secret, "p2pdrive/offer/v1")[:16])`（无 secret 不带 auth）；
3. listener `Authorize(meta)` 失败 → `LEAVE`，不建 PC、不打洞；通过 → 建 PC、回 `ANSWER`、互发 `CANDIDATE`；
4. ctl DataChannel 打开后互发 `{"type":"init","proto":"..."}`（classic 另带 `id/pk/fp/sig`：节点用 Ed25519 密钥对 `"p2pdrive/dtls/v1|<nodeID>|<fp>"` 签名，对端校验签名、nodeID 与信号来源一致、`fp` 等于实测 DTLS 证书 sha256 指纹；浏览器可省略这组字段）；proto 不一致 → error 并关会话；
5. `classic` 在 ctl 上直接跑 mux；`quic`/`hy2` 通过 pion ICE `Dial/Accept` 得到 `*ice.Conn` 后跑相应传输（TLS/hysteria 握手阶段按对端 nodeID 校验证书公钥）。

- 身份：`Config.Cert` 为空时 `New` 生成临时随机 Ed25519 证书并令 `PeerID` = 该身份的 nodeID（测试与一次性拨号端）；节点由 `identity.Key.TLSCertificate()` 注入，`PeerID = key.NodeID()`。

## classic mux 约定

- 帧 `[type:1][streamID:4][len:4][payload]` 大端；type：1=OPEN、2=DATA、3=CLOSE、4=KEEPALIVE、5=KEEPALIVE_ACK、6=RESET。
- 流 ID：发起方（dialer/浏览器）奇数，接收方偶数；`CLOSE` 半关，`RESET` 异常终止；单流 DATA ≤ 32 KiB；单会话 ≤ 256 流。
- KEEPALIVE 15s，对端回 ACK；双方都回过 ACK 后 45s 无帧判死；发送端 `BufferedAmount > 4 MiB` 等 low-water（1 MiB），只有 DATA 走背压。

## 约定 / 限制

- 节点一次只跑一种 `--proto`；两端协议必须一致。`classic` 任何节点可接（浏览器唯一路径）；给浏览器供文件要用 `--proto classic`。invite 的 `p=` 会写进节点监听协议，拨号端据此选协议（未写时按 `quic` 再 `classic` 顺序尝试）。
- `DialOptions.Direct` / `Link.Addr()`：`Config.ListenAddr`（默认 `:0`）上的免信令直连 UDP 监听，只支持 quic（hy2 单会话监听）；classic 无直连。
- **ICE 只配置 STUN**：默认列表为 `stun:stun.cloudflare.com:3478`、`stun:stun.l.google.com:19302`、`stun:stun.miwifi.com:3478`、`stun:stun.qq.com:3478`；`--stun` 可覆盖（URI 形式 `stun:host:port`）。**没有 TURN 配置/中继支持**，真实公网 NAT 穿透未验收。
- 依赖：`gorilla/websocket`、`pion/ice/v4`、`pion/stun/v4`、`pion/webrtc/v4`、`quic-go`、`apernet/hysteria/core/v2`。

## 测试
CI：`go test ./net/`（本机假信令 broker；`-short` 跳 hy2）。覆盖 classic/quic 双向多流、proto 不匹配、错 secret、直连 QUIC 等。