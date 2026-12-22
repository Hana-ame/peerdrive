# p2pdrive 与同类工具对比

> 对比口径：自托管能力、文件是否原地零拷贝、是否有浏览器端、是否常驻文件库、是否支持邀请链接/短码、是否支持多 scope 权限、是否断点续传+整文件校验、是否不把文件存到中心、是否免费/无账号、是否开源、一次性传文件是否省事、成熟度。

图例：✅ 支持 / 原生；❌ 不支持；⚠️ 部分支持、有前提或尚未做稳。

## 核心同类对比

| 项目 | 自托管/自建 | 文件原地零拷贝 | 浏览器直接用 | CLI | 常驻文件库/合集 | 邀请链接/短码 | 多 scope/子目录权限 | 断点续传+整文件校验 | 文件不存中心 | 免费/无账号 | 开源 | 一次性传文件省事 | 成熟度 |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| **p2pdrive** | ✅ | ✅ | ✅（只读控制台） | ✅ | ✅ | ✅ 长邀请链接，❌ 短码 | ✅ | ✅ CLI/浏览器分块校验 + 断点续传 | ✅ 仅信令 | ✅ | ✅ MIT | ❌ | ⚠️ 开发预览；缺 TURN；实网 NAT 未验证 |
| **croc** | ✅ 可自建 relay | ❌ | ❌ | ✅ | ❌ | ✅ 短码 | ❌ | ✅ | ✅ relay 中转不存文件 | ✅ | ✅ | ✅ | ✅ |
| **magic-wormhole** | ✅ 可自建 mailbox/transit | ❌ | ❌ | ✅ | ❌ | ✅ 短码 | ❌ | ⚠️ | ✅ | ✅ | ✅ | ✅ | ✅ |
| **FilePizza** | ✅ | ❌ | ✅ | ❌ | ❌ | ✅ 链接 | ❌ | ⚠️ | ✅ WebRTC 直传 | ✅ | ✅ | ✅ | ✅ |
| **PairDrop** | ✅ | ❌ | ✅ | ❌ | ❌ | ⚠️ 局域网/房间配对 | ❌ | ❌ | ✅ | ✅ | ✅ | ✅ | ✅ |
| **LocalSend** | ✅ 无中心服务 | ❌ | ❌ | ⚠️ 以 GUI 为主 | ❌ | ❌ 局域网发现 | ❌ | ⚠️ | ✅ | ✅ | ✅ | ✅ 局域网 | ✅ |
| **wormhole.app** | ❌ 托管服务 | ❌ | ✅ | ❌ | ❌ | ✅ 链接 | ❌ | ⚠️ | ⚠️ E2E，传输路径视网络 | ✅ 有免费额度 | ❌ | ✅ | ✅ |
| **Syncthing** | ✅ | ❌ 同步副本 | ⚠️ 仅本地 Web GUI | ✅/⚠️ | ✅ 同步文件夹 | ❌ 设备 ID 配对 | ❌ 设备/文件夹级 | ✅ | ✅ | ✅ | ✅ | ❌ 持续同步 | ✅ |

## 更多 P2P / 直传类补充

| 项目 | 类型 | 自托管 | 浏览器接收 | 文件不落中心 | 常驻文件库 | 多 scope 权限 | 链接/短码 | 开源 |
|---|---|---|---|---|---|---|---|---|
| **Sendme**（n0-computer/iroh） | CLI P2P | ✅ 直连/relay 可走 | ❌ | ✅ | ❌ | ❌ | ✅ ticket | ✅ |
| **OnionShare** | 自托管 + Tor | ✅ | ✅（Tor Browser / onion） | ✅ | ⚠️ 进程运行期间 | ❌ | ✅ onion 地址 | ✅ |
| **Snapdrop** | 浏览器局域网 | ⚠️ 可自建 | ✅ | ✅ WebRTC | ❌ | ❌ | ⚠️ 附近设备/房间 | ✅ |
| **ShareDrop** | 浏览器互传 | ⚠️ 可自建 | ✅ | ✅ WebRTC | ❌ | ❌ | ✅ 房间链接 | ✅ |
| **Warpinator** | 局域网 GUI | ✅ 无中心服务 | ❌ 需客户端 | ✅ | ❌ | ❌ | ❌ | ✅ |
| **LANDrop** | 局域网 GUI | ✅ 无中心服务 | ❌ 需客户端 | ✅ | ❌ | ❌ | ❌ | ✅ |
| **KDE Connect** | 局域网多设备 | ✅ | ❌ | ✅ | ❌ | ❌ | ❌ | ✅ |
| **Instant.io / WebTorrent** | 浏览器种子分享 | ⚠️ 可用公共站点 | ✅ | ✅ 需做种在线 | ❌ | ❌ | ✅ magnet 链接 | ✅ |
| **Resilio Sync** | P2P 持续同步 | ✅ | ❌ | ✅ | ✅ 同步文件夹 | ⚠️ 文件夹/设备权限 | ✅ 文件夹密钥 | ❌ 免费版闭源 |
| **IPFS / Kubo** | 内容寻址网络 | ✅ | ✅ 网关 | ✅ | ⚠️ 需 pin/节点在线 | ❌ 主要靠网关/授权层 | ✅ CID | ✅ |

重点差异：

- **Sendme**：最接近 `croc` 的 CLI 替代，短票据/链接直传，基于 iroh；没有常驻文件库和 scope。
- **OnionShare**：最接近“本地常驻节点 + 浏览器访问”，但入口是 Tor onion 地址，接收端通常需要 Tor Browser。
- **Snapdrop / ShareDrop**：浏览器局域/房间互传，和 `PairDrop` 同一路数。
- **Warpinator / LANDrop / KDE Connect**：纯局域网 GUI 工具，不走公网邀请链接。
- **Resilio Sync**：商业闭源 P2P 同步，适合持续同步目录，不是一次性链接分享。

## 非 P2P、但解决“发链接下载”的同类

这些方案由自建服务器保存文件，接收端更省心，但文件会落到服务器磁盘，不是“原地引用 + 点对点传输”。

| 项目 | 说明 |
|---|---|
| **PicoShare** | 极简自托管文件分享链接，开源 |
| **Pingvin Share** | 类似 WeTransfer 的自托管分享站，开源 |
| **Linx** | 自托管文件上传/分享服务器，开源 |
| **Send（timvisee/send）** | Firefox Send 的开源衍生，加密文件暂存服务器 |
| **Filebrowser** | 自托管文件管理与直链下载，开源 |
| **Nextcloud / Seafile** | 完整私有网盘，不是 P2P |

## 结论

- 只传一次文件：`croc` / `magic-wormhole` / `FilePizza` / `Sendme` 更省事。
- 局域网互传：`PairDrop` / `LocalSend` / `Warpinator` / `LANDrop`。
- 持续同步目录：`Syncthing` / `Resilio Sync`。
- 托管网页发链接：`wormhole.app`。
- 自托管常驻节点 + 浏览器只读浏览 + 多 scope 权限 + 文件原地不动：当前这张表里只有 **p2pdrive** 这套组合。

p2pdrive 当前主要短板：真实公网缺少 TURN/中转兜底、安装启动仍偏开发态、token 没有单 token 吊销、真实公网 NAT 穿透未验证（CI 已用本地回环/本地信令覆盖 List / Pull / BrowserSave 三条 e2e）。

## 链接

- p2pdrive: https://github.com/Hana-ame/peerdrive
- croc: https://github.com/schollz/croc
- magic-wormhole: https://github.com/magic-wormhole/magic-wormhole
- FilePizza: https://github.com/kern/filepizza
- PairDrop: https://github.com/schlagmichdoch/PairDrop
- LocalSend: https://localsend.org
- wormhole.app: https://wormhole.app
- Syncthing: https://syncthing.net
- Sendme: https://github.com/n0-computer/sendme
- OnionShare: https://onionshare.org
- Warpinator: https://github.com/linuxmint/warpinator
- LANDrop: https://landrop.app
- KDE Connect: https://kdeconnect.kde.org
- ShareDrop: https://www.sharedrop.io
- Snapdrop: https://snapdrop.net
- Instant.io: https://instant.io
- IPFS: https://ipfs.tech
- Resilio Sync: https://www.resilio.com/sync/
- PicoShare: https://github.com/mtlynch/picoshare
- Pingvin Share: https://github.com/stonith404/pingvin-share
- Linx: https://github.com/andreimarcu/linx-server
- Send: https://github.com/timvisee/send
- Filebrowser: https://github.com/filebrowser/filebrowser