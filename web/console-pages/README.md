# web/console-pages — GitHub Pages 网页控制台

浏览器端只读消费控制台，部署在 GitHub Pages：

`https://hana-ame.github.io/peerdrive/`

它和本地 `p2pdrive` 节点通过 **PeerJS 兼容信令 + WebRTC DataChannel（classic）** 互通：

1. 粘贴 `p2pdrive://<nodeID>?s=<signal>&t=<token>` 邀请链接；
2. 浏览器连接 `s=` 信令，与节点建立 DataChannel；
3. `hello` 用 token 鉴权，按 token scope 拉取 `share.get` 清单；
4. 点击条目下载：节点声明 `chunk.v1` 时先 `x.chunk.manifest` 取完整分块清单，再逐块 `x.chunk.open` 读取并校验每块 sha256，交给浏览器流式写盘（File System Access；不支持时 Blob 回退），最后整文件 sha256 校验通过后才提交/下载；旧节点或 `x.chunk.manifest` 返回 `UNSUPPORTED` 时自动回退 `blob.open` 原始字节流（`off > 0` 范围读取也走 `blob.open`）。分块读取每次先把整块（≤1 MiB）收齐并校验通过才写入，单块超时/截断/校验失败自动重试当前块（默认最多 3 次尝试）；**同页面内整条 WebRTC 连接断开会自动重连并从已完成块/字节续传，不 abort 临时文件**（默认最多 3 次重连；重连后 entry sha/size 变化则报错）。**刷新或重开页面后仍可续传（P1b，路线 A）**：已收字节保存在 OPFS `.part`，元数据（inviteKey/path/sha/size/chunk 位图/done 等）保存在 IndexedDB；重新连接同一 invite 后，“未完成的下载”面板会列出任务，点“继续下载/导出”校验已有前缀后从下一块/字节续传，整文件 sha256 通过后再写入目标文件并清理临时分片；网络失败保留进度，用户取消/条目变化/校验失败会清理，支持手动“丢弃”。（OPFS 暂存会额外占用一份磁盘空间；不支持 File System Access 时最终落盘仍是 Blob 回退，内存占用风险见 [TODO/gh-pages-resume.md](../../TODO/gh-pages-resume.md)）；
5. 条目行直接显示完整 `sha256`，点击 sha 文字即可复制完整值（不再单独提供“复制 sha”按钮）；
6. 图片 / 视频 / 文本条目额外显示“预览”：通过同一 SDK `open` 流读取到浏览器内存（支持 `chunk.v1` 时同样走分块读取并逐块校验），图片/视频完整校验 sha256 后用 `Blob URL` 在弹层直接显示，文本在 `<pre>` 中显示（超过 2 MiB 时只显示前 2 MiB 并提示未校验整文件）；图片预览上限 128 MiB、视频 1 GiB，超过会提示下载后查看；
7. 节点信息条展示 `chunk.v1` 能力标记，传输记录显示分块数量（`分块 N 块 · …`）。

文件内容只在浏览器与本地节点之间 P2P 传输，不经过 GitHub Pages；页面本身是单个静态 `index.html`，内联 `web/sdk`，无外部脚本/样式/图片依赖。

## 本地节点准备

```bash
# 浏览器只能走 classic（WebRTC DataChannel）；默认信令是公共 PeerJS，可用 --signal 覆盖
p2pdrive serve --proto classic

# 入库（ingest 默认原地引用，不复制文件；需要独立副本加 --copy）
p2pdrive ingest ./movie.mkv --collection media --path movies/movie.mkv

# 签发只读 share token 与邀请 URI（scope 直接写入 token；邀请自动带 s= 默认公共 PeerJS）
p2pdrive token --scope media --ttl 24h
```

把输出的 `invite: p2pdrive://...` 粘贴到页面，或拼成：

```
https://hana-ame.github.io/peerdrive/#u=<urlencoded invite>
```

即可自动连接。注意：

- 浏览器不能使用 `d=` 直连地址（`connect()` 会要求 `s=` 信令）；
- 默认信令是公共 PeerJS（`wss://0.peerjs.com`）；对稳定性/隐私有要求时用 `--signal` 换自建 PeerServer（`--signal ""` 会关闭信令，浏览器无法连接）；
- `token` 是 bearer 凭证，注意 scope 与 TTL；
- 页面是只读消费端（浏览、预览 + 下载），不调用本地 HTTP 管理 API；`web/console` 仍是本地管理面。

## 开发 / 构建

单文件入口：`web/console-pages/index.html`（含 `// ==== sdk:begin ====` / `// ==== sdk:end ====` 标记）。

修改 `web/sdk/*.js` 或页面代码后，重新内联 SDK：

```bash
node web/console-pages/build.mjs
```

`web/sdk/console-pages.test.mjs` 会在 CI 中校验：

- 内联 SDK 与 `web/sdk` 源码逐字节一致；
- 无外链脚本/样式/资源、无 `import ... from` / `export`；
- 内联脚本可编译、引用的 DOM id 存在、不使用 `innerHTML` 写远端数据。

## 部署

`.github/workflows/pages.yml` 在 `1214-web-console` 分支 push 或手动 `workflow_dispatch` 时：

1. 校验 `node web/console-pages/build.mjs` 无 diff；
2. 只把 `index.html` 与 `.nojekyll` 打进 Pages artifact；
3. 通过 `actions/deploy-pages` 发布到 GitHub Pages。

> 首次部署前需确保仓库 Pages 环境允许 `1214-web-console` 分支部署（Environment `github-pages` → Deployment branches）。