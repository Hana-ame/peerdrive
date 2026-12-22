# STATUS · `1214-web-console`

> 最后核对：2026-12-23。本分支只维护 GitHub Pages 控制台；主线实现状态见 `1214` 分支的 `STATUS.md`。

## 已完成

- GitHub Pages 只读控制台：输入 `p2pdrive://` 邀请 URI，浏览器经 `classic` 直连节点，读取 `ShareSnapshot`、预览图片/视频/文本、保存文件。
- `web/sdk` 支持 `chunk.v1`：`x.chunk.manifest` 分页 + `x.chunk.open` 逐块读取并校验 SHA-256，旧节点/`off>0` 回退 `blob.open`；保存完成后整文件 SHA-256 校验。
- 单块失败自动重试（默认 3 次）。
- 同页面断线自动重连续传（P1a）：`Client.reconnect()`、按块/按字节续传、重连后 entry `sha/size` 变化抛 `ERR_ENTRY_CHANGED`、界面显示重连与已续传进度。
- Pages 部署工作流：`.github/workflows/pages.yml`，发布 <https://hana-ame.github.io/peerdrive/>。

## 待办

- P1b：刷新页面 / 重开浏览器后续传（设计见 `TODO/gh-pages-resume.md`）；
- 将本分支的 Pages 控制台改动与主线 `1214` 的后续更新（native `pull` 分块、e2e 真断言、性能冒烟等）同步/合并；
- 真实公网 NAT 穿透联调（当前仅 STUN，无 TURN 中转）。

## 说明

- 本分支基于早期 `1214` 合流点；主线 `1214` 上已有更新的 native chunk、e2e 与文档重写，不要用本分支代码判断主线状态。
- 遵循 CI-only：本地不跑 `go test` / `node --test`；页面改动后用 `node web/console-pages/build.mjs` 重建产物并由 CI 验证。