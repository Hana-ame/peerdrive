# p2pdrive 与同类工具对比

> 对比口径：自托管能力、文件是否原地零拷贝、是否有浏览器端、是否常驻文件库、是否支持邀请链接/短码、是否支持多 scope 权限、是否断点续传+整文件校验、是否不把文件存到中心、是否免费/无账号、是否开源、一次性传文件是否省事、成熟度。

图例：✅ 支持 / 原生；❌ 不支持；⚠️ 部分支持、有前提或尚未做稳；— 原对比未确认，不代表否定。

## P2P / 直传 / 同步类对比

| 项目 | 类型 | 自托管/自建 | 文件原地零拷贝 | 浏览器直接用 | CLI | 常驻文件库/合集 | 邀请链接/短码 | 多 scope/子目录权限 | 断点续传+整文件校验 | 文件不存中心 | 免费/无账号 | 开源 | 一次性传文件省事 | 成熟度 |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| **p2pdrive** | 常驻节点 + P2P 网盘 | ✅ | ✅ | ✅（只读控制台） | ✅ | ✅ | ✅ 长邀请链接，❌ 短码 | ✅ | ✅ CLI 断点 + sha256；浏览器有校验 | ✅ 仅信令 | ✅ | ✅ MIT | ❌ | ⚠️ MVP 预览，缺 TURN/实网 e2e |
| **croc** | CLI P2P 传文件 | ✅ 可自建 relay | ❌ | ❌ | ✅ | ❌ | ✅ 短码 | ❌ | ✅ | ✅ relay 中转不存文件 | ✅ | ✅ | ✅ | ✅ |
| **magic-wormhole** | CLI P2P 传文件 | ✅ 可自建 mailbox/transit | ❌ | ❌ | ✅ | ❌ | ✅ 短码 | ❌ | ⚠️ | ✅ | ✅ | ✅ | ✅ | ✅ |
| **FilePizza** | 浏览器 WebRTC 传文件 | ✅ | ❌ | ✅ | ❌ | ❌ | ✅ 链接 | ❌ | ⚠️ | ✅ WebRTC 直传 | ✅ | ✅ | ✅ | ✅ |
| **PairDrop** | 浏览器局域网/房间互传 | ✅ | ❌ | ✅ | ❌ | ❌ | ⚠️ 局域网/房间配对 | ❌ | ❌ | ✅ | ✅ | ✅ | ✅ | ✅ |
| **LocalSend** | 局域网 GUI | ✅ 无中心服务 | ❌ | ❌ | ⚠️ 以 GUI 为主 | ❌ | ❌ 局域网发现 | ❌ | ⚠️ | ✅ | ✅ | ✅ | ✅ 局域网 | ✅ |
| **wormhole.app** | 托管网页传文件 | ❌ 托管服务 | ❌ | ✅ | ❌ | ❌ | ✅ 链接 | ❌ | ⚠️ | ⚠️ E2E，传输路径视网络 | ✅ 有免费额度 | ❌ | ✅ | ✅ |
| **Syncthing** | P2P 持续同步 | ✅ | ❌ 同步副本 | ⚠️ 仅本地 Web GUI | ✅/⚠️ | ✅ 同步文件夹 | ❌ 设备 ID 配对 | ❌ 设备/文件夹级 | ✅ | ✅ | ✅ | ✅ | ❌ 持续同步 | ✅ |
| **Sendme**（n0-computer/iroh） | CLI P2P | ✅ 直连/relay 可走 | — | ❌ | ✅ | ❌ | ✅ ticket | ❌ | — | ✅ | ✅ | ✅ | ✅ | ⚠️ |
| **OnionShare** | 自托管 + Tor | ✅ | — | ✅（Tor Browser / onion） | ✅ | ⚠️ 进程运行期间 | ✅ onion 地址 | ❌ | — | ✅ | ✅ | ✅ | ⚠️ 需 Tor Browser | ✅ |
| **Snapdrop** | 浏览器局域网 | ⚠️ 可自建 | — | ✅ | ❌ | ❌ | ⚠️ 附近设备/房间 | ❌ | ❌ | ✅ WebRTC | ✅ | ✅ | ✅ 局域网 | ✅ |
| **ShareDrop** | 浏览器互传 | ⚠️ 可自建 | — | ✅ | ❌ | ❌ | ✅ 房间链接 | ❌ | ❌ | ✅ WebRTC | ✅ | ✅ | ✅ | ✅ |
| **Warpinator** | 局域网 GUI | ✅ 无中心服务 | — | ❌ 需客户端 | ❌ | ❌ | ❌ | ❌ | — | ✅ | ✅ | ✅ | ✅ 局域网 | ✅ |
| **LANDrop** | 局域网 GUI | ✅ 无中心服务 | — | ❌ 需客户端 | ❌ | ❌ | ❌ | ❌ | — | ✅ | ✅ | ✅ | ✅ 局域网 | ✅ |
| **KDE Connect** | 局域网多设备 | ✅ | — | ❌ | ❌ | ❌ | ❌ | ❌ | — | ✅ | ✅ | ✅ | ✅ 局域网 | ✅ |
| **Instant.io / WebTorrent** | 浏览器种子分享 | ⚠️ 可用公共站点 | — | ✅ | ⚠️ | ❌ | ✅ magnet 链接 | ❌ | ✅ | ✅ 需做种在线 | ✅ | ✅ | ❌ 需做种在线 | ✅ |
| **Resilio Sync** | P2P 持续同步 | ✅ | ❌ 同步副本 | ❌ | ⚠️ | ✅ 同步文件夹 | ✅ 文件夹密钥 | ⚠️ 文件夹/设备权限 | ✅ | ✅ | ⚠️ 免费版 | ❌ 免费版闭源 | ❌ 持续同步 | ✅ |
| **IPFS / Kubo** | 内容寻址网络 | ✅ | — | ✅ 网关 | ✅ | ⚠️ 需 pin/节点在线 | ✅ CID | ❌ 主要靠网关/授权层 | ⚠️ 内容寻址校验 | ✅ | ✅ | ✅ | ❌ | ✅ |

重点差异：

- **Sendme**：最接近 `croc` 的 CLI 替代，短票据/链接直传，基于 iroh；没有常驻文件库和 scope。
- **OnionShare**：最接近“本地常驻节点 + 浏览器访问”，但入口是 Tor onion 地址，接收端通常需要 Tor Browser。
- **Snapdrop / ShareDrop**：浏览器局域/房间互传，和 `PairDrop` 同一路数。
- **Warpinator / LANDrop / KDE Connect**：纯局域网 GUI 工具，不走公网邀请链接。
- **Resilio Sync**：商业闭源 P2P 同步，适合持续同步目录，不是一次性链接分享。
- **Instant.io / WebTorrent**：需要持续做种在线，更像浏览器种子分享，不是常驻文件库。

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

p2pdrive 当前主要短板：真实公网缺少 TURN/中转兜底、安装启动仍偏开发态、token 没有单 token 吊销、e2e 三条黄金脚本仍未完成实网验证。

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