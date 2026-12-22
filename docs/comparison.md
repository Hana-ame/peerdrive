# p2pdrive 与同类工具对比

> 对比口径：自托管能力、文件是否原地零拷贝、是否有浏览器端、是否常驻文件库、是否支持邀请链接/短码、是否支持多 scope 权限、是否断点续传+整文件校验、是否不把文件存到中心、是否免费/无账号、是否开源、一次性传文件是否省事、成熟度。

图例：✅ 支持 / 原生；❌ 不支持；⚠️ 部分支持、有前提或尚未做稳；— 原对比未确认，不代表否定。

## P2P / 直传 / 同步类对比

> 为适配窄屏，下面改为“项目 / 类型 / 对比要点”紧凑表，不再使用 15 列宽表。

| 项目 | 类型 | 对比要点 |
|---|---|---|
| **p2pdrive** | 常驻节点 + P2P 网盘 | 自托管 ✅ · 零拷贝 ✅ · 浏览器 ✅（只读控制台） · CLI ✅ · 常驻库 ✅ · 链接 ✅ 长邀请链接 / ❌ 短码 · scope ✅ · 续传/校验 ✅（CLI 断点 + sha256，浏览器有校验）<br>不存中心 ✅ 仅信令 · 免费 ✅ · 开源 ✅ MIT · 一次性省事 ❌ · 成熟度 ⚠️ MVP 预览，缺 TURN/实网 e2e |
| **croc** | CLI P2P 传文件 | 自托管 ✅ 可自建 relay · 零拷贝 ❌ · 浏览器 ❌ · CLI ✅ · 常驻库 ❌ · 链接 ✅ 短码 · scope ❌ · 续传/校验 ✅<br>不存中心 ✅ relay 中转不存文件 · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ · 成熟度 ✅ |
| **magic-wormhole** | CLI P2P 传文件 | 自托管 ✅ 可自建 mailbox/transit · 零拷贝 ❌ · 浏览器 ❌ · CLI ✅ · 常驻库 ❌ · 链接 ✅ 短码 · scope ❌ · 续传/校验 ⚠️<br>不存中心 ✅ · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ · 成熟度 ✅ |
| **FilePizza** | 浏览器 WebRTC 传文件 | 自托管 ✅ · 零拷贝 ❌ · 浏览器 ✅ · CLI ❌ · 常驻库 ❌ · 链接 ✅ 链接 · scope ❌ · 续传/校验 ⚠️<br>不存中心 ✅ WebRTC 直传 · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ · 成熟度 ✅ |
| **PairDrop** | 浏览器局域网/房间互传 | 自托管 ✅ · 零拷贝 ❌ · 浏览器 ✅ · CLI ❌ · 常驻库 ❌ · 链接 ⚠️ 局域网/房间配对 · scope ❌ · 续传/校验 ❌<br>不存中心 ✅ · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ · 成熟度 ✅ |
| **LocalSend** | 局域网 GUI | 自托管 ✅ 无中心服务 · 零拷贝 ❌ · 浏览器 ❌ · CLI ⚠️ 以 GUI 为主 · 常驻库 ❌ · 链接 ❌ 局域网发现 · scope ❌ · 续传/校验 ⚠️<br>不存中心 ✅ · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ 局域网 · 成熟度 ✅ |
| **wormhole.app** | 托管网页传文件 | 自托管 ❌ 托管服务 · 零拷贝 ❌ · 浏览器 ✅ · CLI ❌ · 常驻库 ❌ · 链接 ✅ 链接 · scope ❌ · 续传/校验 ⚠️<br>不存中心 ⚠️ E2E，传输路径视网络 · 免费 ✅ 有免费额度 · 开源 ❌ · 一次性省事 ✅ · 成熟度 ✅ |
| **Syncthing** | P2P 持续同步 | 自托管 ✅ · 零拷贝 ❌ 同步副本 · 浏览器 ⚠️ 仅本地 Web GUI · CLI ✅/⚠️ · 常驻库 ✅ 同步文件夹 · 链接 ❌ 设备 ID 配对 · scope ❌ 设备/文件夹级 · 续传/校验 ✅<br>不存中心 ✅ · 免费 ✅ · 开源 ✅ · 一次性省事 ❌ 持续同步 · 成熟度 ✅ |
| **Sendme**（n0-computer/iroh） | CLI P2P | 自托管 ✅ 直连/relay 可走 · 零拷贝 — · 浏览器 ❌ · CLI ✅ · 常驻库 ❌ · 链接 ✅ ticket · scope ❌ · 续传/校验 —<br>不存中心 ✅ · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ · 成熟度 ⚠️ |
| **OnionShare** | 自托管 + Tor | 自托管 ✅ · 零拷贝 — · 浏览器 ✅（Tor Browser / onion） · CLI ✅ · 常驻库 ⚠️ 进程运行期间 · 链接 ✅ onion 地址 · scope ❌ · 续传/校验 —<br>不存中心 ✅ · 免费 ✅ · 开源 ✅ · 一次性省事 ⚠️ 需 Tor Browser · 成熟度 ✅ |
| **Snapdrop** | 浏览器局域网 | 自托管 ⚠️ 可自建 · 零拷贝 — · 浏览器 ✅ · CLI ❌ · 常驻库 ❌ · 链接 ⚠️ 附近设备/房间 · scope ❌ · 续传/校验 ❌<br>不存中心 ✅ WebRTC · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ 局域网 · 成熟度 ✅ |
| **ShareDrop** | 浏览器互传 | 自托管 ⚠️ 可自建 · 零拷贝 — · 浏览器 ✅ · CLI ❌ · 常驻库 ❌ · 链接 ✅ 房间链接 · scope ❌ · 续传/校验 ❌<br>不存中心 ✅ WebRTC · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ · 成熟度 ✅ |
| **Warpinator** | 局域网 GUI | 自托管 ✅ 无中心服务 · 零拷贝 — · 浏览器 ❌ 需客户端 · CLI ❌ · 常驻库 ❌ · 链接 ❌ · scope ❌ · 续传/校验 —<br>不存中心 ✅ · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ 局域网 · 成熟度 ✅ |
| **LANDrop** | 局域网 GUI | 自托管 ✅ 无中心服务 · 零拷贝 — · 浏览器 ❌ 需客户端 · CLI ❌ · 常驻库 ❌ · 链接 ❌ · scope ❌ · 续传/校验 —<br>不存中心 ✅ · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ 局域网 · 成熟度 ✅ |
| **KDE Connect** | 局域网多设备 | 自托管 ✅ · 零拷贝 — · 浏览器 ❌ · CLI ❌ · 常驻库 ❌ · 链接 ❌ · scope ❌ · 续传/校验 —<br>不存中心 ✅ · 免费 ✅ · 开源 ✅ · 一次性省事 ✅ 局域网 · 成熟度 ✅ |
| **Instant.io / WebTorrent** | 浏览器种子分享 | 自托管 ⚠️ 可用公共站点 · 零拷贝 — · 浏览器 ✅ · CLI ⚠️ · 常驻库 ❌ · 链接 ✅ magnet 链接 · scope ❌ · 续传/校验 ✅<br>不存中心 ✅ 需做种在线 · 免费 ✅ · 开源 ✅ · 一次性省事 ❌ 需做种在线 · 成熟度 ✅ |
| **Resilio Sync** | P2P 持续同步 | 自托管 ✅ · 零拷贝 ❌ 同步副本 · 浏览器 ❌ · CLI ⚠️ · 常驻库 ✅ 同步文件夹 · 链接 ✅ 文件夹密钥 · scope ⚠️ 文件夹/设备权限 · 续传/校验 ✅<br>不存中心 ✅ · 免费 ⚠️ 免费版 · 开源 ❌ 免费版闭源 · 一次性省事 ❌ 持续同步 · 成熟度 ✅ |
| **IPFS / Kubo** | 内容寻址网络 | 自托管 ✅ · 零拷贝 — · 浏览器 ✅ 网关 · CLI ✅ · 常驻库 ⚠️ 需 pin/节点在线 · 链接 ✅ CID · scope ❌ 主要靠网关/授权层 · 续传/校验 ⚠️ 内容寻址校验<br>不存中心 ✅ · 免费 ✅ · 开源 ✅ · 一次性省事 ❌ · 成熟度 ✅ |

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