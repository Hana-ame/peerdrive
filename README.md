# peerdrive · GitHub Pages 控制台（`1214-web-console` 分支）

本分支用于维护 **只读浏览器控制台**，构建后部署到 GitHub Pages：<https://hana-ame.github.io/peerdrive/>。

它不连接任何本地管理 API：打开页面后输入 `p2pdrive://` 邀请 URI，浏览器通过 `classic`（WebRTC DataChannel）直连节点，读取当前 token scope 的 `ShareSnapshot`，浏览图片/视频/文本预览或下载条目。零账号、零中心存储；节点需要以 `--proto classic` 启动。

## 当前功能

- **浏览**：使用邀请 URI 直连节点（默认信令为邀请里的 `s`，通常是公共 PeerJS `wss://0.peerjs.com`；可自定义）。
- **分块读取**：节点声明 `chunk.v1` 且从头读取时，`web/sdk` 先取分页 `x.chunk.manifest`，再并发逐块 `x.chunk.open` 并校验每块 SHA-256；旧节点或 `off>0` 回退 `blob.open`。整文件保存完成后校验 SHA-256。
- **保存**：支持 `showSaveFilePicker` 的浏览器流式写盘；无该 API 时回退内存 Blob，校验通过后才触发下载。
- **同页面断线续传（P1a）**：整条 WebRTC 连接断开后自动用原 invite 重连，分块模式从已完成块继续、blob 模式按已写字节继续（默认最多 3 次重连）；重连后核对 entry 的 `sha/size`，变化抛 `ERR_ENTRY_CHANGED`。界面显示重连次数与“已续传”进度。
- **刷新续传（P1b）**：未实现，刷新页面后会从头开始；见 [TODO/gh-pages-resume.md](TODO/gh-pages-resume.md)。

## 目录

```
web/console-pages/      Pages 控制台源码（index.html + build.mjs + README.md）
web/sdk/                零依赖 ESM SDK（含 Client.reconnect / ChunkBodyReader）
web/panel/              单文件 panel.html（由 build.mjs 内联 SDK 生成）
TODO/gh-pages-resume.md P1a 已完成项 / P1b 设计待办
.github/workflows/      构建并部署 Pages 的工作流
```

## 开发与部署

- 这是独立分支，基于早期 `1214` 合流点；主线的后续更新（native `pull` 分块接入、e2e 真断言、性能冒烟、文档重写）在 `1214` 分支，尚未合入本分支。
- Pages 构建与部署由 `.github/workflows/pages.yml`（`Deploy web console to Pages`）负责；推送本分支或手动触发后发布 `web/console-pages/` 产物。
- 本地不执行构建/测试（遵循项目 CI-only 约束）：`node --test web/sdk`、Go 测试等均由 CI 运行；本地只允许 `node --check`、`node web/console-pages/build.mjs` 等静态检查/产物重建（改页面后需重建 `web/console-pages/index.html` 与相关内联产物并一起提交）。

## 与本地管理台的区别

- **本地管理台**（`p2pdrive serve` 的 `/`）：调本机 `api`，可上传、登记本机文件、签发 token、发起远端拉取；源码 `web/console/`。
- **Pages 控制台**（本分支）：纯浏览器消费端，只凭邀请 URI 浏览/保存远端节点文件，不能写本地节点，也没有管理 API。

## 已知限制

- 浏览器只能走 `classic`，目标节点必须 `--proto classic`；节点与客户端均无 TURN 中转（ICE 仅 STUN），真实公网 NAT 穿透未验收。
- 没有账号体系；只读 token 泄露后可按 scope 访问，建议使用最小 scope 与较短 TTL。

主线架构、协议、CLI 与数据模型文档以 `1214` 分支的 `README.md`、`STATUS.md`、`docs/` 为准。