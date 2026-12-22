# p2pdrive 管理台（Web 管理薄层）

> 相关文档：[README](../README.md) · [CLI 用法与参数教程](cli.md) · [api 模块说明](../api/README.md) · [web/console 源码](../web/console/index.html)

## 概览

管理台是 `p2pdrive serve` 自带的本地 Web 管理薄层，和本地 HTTP API **共用同一个监听地址**（`--api`，默认 `127.0.0.1:7460`）。它不单独起进程，不依赖 GitHub Pages，也不引入反向代理。

| 路径 | 用途 | 实现 |
|---|---|---|
| `/` | 管理台页面（合集 / 分享 / 传输 / 节点四个页签） | [web/console/index.html](../web/console/index.html)、[web/console/console.js](../web/console/console.js)、[web/console/console.css](../web/console/console.css) |
| `/api/*` | 本地管理 API（JSON + SSE） | [api/routes.go](../api/routes.go)、[api/README.md](../api/README.md) |
| `/__web/session`、`/__web/login`、`/__web/logout` | 管理台会话与登录 | [api/web.go](../api/web.go) |
| `/console/*` | 旧路径兼容，鉴权后 301 重定向到 `/` | [api/static.go](../api/static.go) |

```text
浏览器
  │  HTTP
  ▼
p2pdrive serve --api 127.0.0.1:7460
  ├── /          内嵌的 web/console 静态页面（管理台）
  ├── /api/*     api.Server 路由（同进程、同源）
  └── /__web/*   登录 / 会话 cookie
```

## 快速开始

### 1. 构建

```bash
go build -o p2pdrive ./cmd/p2pdrive
```

### 2. 本机免登录启动

```bash
p2pdrive serve --storage ./node --api 127.0.0.1:7460
```

打开 <http://127.0.0.1:7460/> 即可进入管理台。

### 3. 开启 admin token

```bash
p2pdrive serve --storage ./node \
  --api 127.0.0.1:7460 \
  --admin-token 'change-me'
```

打开管理台后输入 admin token 登录，或直接使用 URL fragment 自动登录：

```text
http://127.0.0.1:7460/#token=change-me
```

`#token=` 的特性：

- token 放在 URL fragment，浏览器不会把它放进 HTTP 请求行或 `Referer` 发送给服务端；
- 页面读取后立刻从地址栏移除，再通过 `POST /__web/login` 换取 HttpOnly cookie；
- 登录成功后，页面请求和 `/api/events` SSE 都使用 `pd_admin` cookie 鉴权；
- 旧写法 `?token=<admin-token>` 仍兼容，但会出现在请求日志里，优先使用 `#token=`。

### 4. 监听非回环地址

```bash
p2pdrive serve --storage ./node \
  --api 0.0.0.0:7460 \
  --admin-token 'change-me'
```

监听非回环地址时必须设置 `--admin-token`，否则 `serve` 直接拒绝启动。未设置 token 时，管理台和 API 都只允许回环访问。

## 登录与鉴权

| 方式 | 用法 | 说明 |
|---|---|---|
| 页面登录 | 打开 `/`，在登录框输入 admin token | 适合第一次打开和日常使用；失败时会显示错误信息 |
| Fragment 自动登录 | 打开 `/#token=<admin-token>` | 推荐；fragment 不随请求发送，读取后立即从地址栏移除 |
| 旧 query 兼容 | 打开 `/?token=<admin-token>` | 仅兼容旧链接；token 会进入请求行和访问日志 |
| API 直接调用 | `Authorization: Bearer <admin-token>` | 脚本 / curl 使用；见 [api/README.md](../api/README.md) |

鉴权细节：

- 登录接口 `POST /__web/login` 校验通过后下发 `pd_admin` cookie，属性为 `HttpOnly`、`SameSite=Strict`、`Path=/`；
- 会话查询 `GET /__web/session` 返回 `{"protected": bool, "authenticated": bool}`；
- `POST /__web/logout` 清除 cookie；
- `/` 静态页面本身不要求先带 token，否则浏览器无法加载登录框；所有 `/api/*` 仍然经过 `authMiddleware` 保护；
- `localPath` 登记会让节点读取服务器本机路径，属于管理员能力；开启非回环访问时务必设置强 admin token，并建议放在可信网络或 HTTPS 反向代理后。

鉴权实现见 [api/web.go](../api/web.go) 和 [api/server.go](../api/server.go)，登录流程测试见 [api/web_test.go](../api/web_test.go)。

## 页面功能

### 合集

- 上传文件：浏览器流式上传到节点 CAS（显示上传进度）；
- 登记本机文件：调用 JSON 形态的 `POST /api/ingest`，零拷贝登记外部路径（`PutRef`），不复制文件；
- 合集列表：显示路径、大小、**完整 sha256**，点击 sha 或复制按钮可复制完整值；
- 下载：每条目右侧的「下载」按钮走 `GET /api/collections/{name}/download?path=<entry-path>`，由浏览器原生下载（`Content-Disposition: attachment`）流式取回；支持 `HEAD` 与单段 `Range` 断点续传，读取不删除节点存储/外部引用源文件；
- 删除合集。

对应接口：`GET /api/collections`、`GET/PUT/DELETE /api/collections/{name}`、`GET /api/collections/{name}/download?path=`、`POST /api/ingest`。详见 [api/README.md](../api/README.md) 与 [api/routes.go](../api/routes.go)。

### 分享

- 输入 scope（合集名、合集内路径前缀或 `all`）和有效期（秒，0 = 不过期）；
- 调用 `POST /api/share/token` 签发 token 和 invite URI，并支持一键复制；
- 可见范围只由 token 中的 scope 决定，没有单独的默认共享配置。

### 传输

- 输入 invite URI、远端路径、本机保存目录后调用 `POST /api/transfers`；
- 任务列表来自 `GET /api/transfers`；
- 任务进度通过 `GET /api/events`（SSE）实时更新；
- 进行中的任务可调用 `DELETE /api/transfers/{id}` 取消；
- 已完成的任务可点「下载」走 `GET /api/transfers/{id}/download`，由浏览器原生下载流式读取本地目标文件（支持 `HEAD`/单段 `Range`，只读不删除 `dst`）。

### 节点

- 显示 `nodeId`、`proto`、`caps`、`signal`、`directAddr`、`secret` 状态；
- 展示并复制当前节点 invite（不含分享 token）；
- 数据来自 `GET /api/node`。

## 路由与鉴权对照

| 路由 | 方法 | 鉴权 | 说明 |
|---|---|---|---|
| `/` | GET / HEAD | 页面本身公开；无 token 模式仅回环 | 管理台静态页面 |
| `/__web/session` | GET | 否 | 返回是否需要登录、当前是否已登录 |
| `/__web/login` | POST | 否 | 校验 `{token}` 并下发 `pd_admin` cookie |
| `/__web/logout` | POST | 否 | 清除 `pd_admin` cookie |
| `/api/node` | GET | 是 | 节点信息与 invite |
| `/api/ingest` | POST | 是 | raw 上传或 JSON `{localPath,collection?,path?}` |
| `/api/collections` | GET | 是 | 合集列表 |
| `/api/collections/{name}` | GET / PUT / DELETE | 是 | 合集详情 / 覆盖 / 删除 |
| `/api/collections/{name}/download?path=` | GET / HEAD | 是 | 条目流式下载（attachment，支持单段 Range） |
| `/api/share/token` | POST | 是 | 签发 scope + TTL token |
| `/api/transfers` | GET / POST | 是 | 任务列表 / 创建拉取任务 |
| `/api/transfers/{id}/download` | GET / HEAD | 是 | 已完成任务的本地目标文件下载（attachment，支持单段 Range） |
| `/api/transfers/{id}` | DELETE | 是 | 取消任务 |
| `/api/events` | GET | 是 | SSE 进度事件流 |
| `/console/` | GET | 是 | 兼容旧路径，301 到 `/` |

“鉴权 = 是”表示设置了 `--admin-token` 时需要 `Authorization: Bearer <token>`、`?token=` 或 `pd_admin` cookie；未设置 token 时仅允许回环地址访问。

## Pages 控制台（`web/console-pages/`）

除本地管理台外，仓库用 `web/console-pages/` 维护网页端控制台，源码与 `1214` 同分支；工作流构建单文件 `index.html` 并推送到 `gh-pages` 分支，GitHub Pages 地址：<https://hana-ame.github.io/peerdrive/>。

- 它只使用浏览器端 `web/sdk`（WebRTC `classic` + 邀请 URI）读取远端节点，不连接本地 `api`，不能上传/登记文件；
- 目标节点需要以 `--proto classic` 启动，并签发对应 scope 的 invite；
- 同页面断线重连续传（P1a）：断线后用原 invite 重连，`ChunkBodyReader` 按 `startIndex` 续读 / blob 模式按 `off` 续读，重连后核对 entry 的 sha/size（变化抛 `ERR_ENTRY_CHANGED`），界面显示重连次数与已续传进度；
- 刷新页面 / 重开浏览器续传（P1b，路线 A）：浏览器支持 OPFS + IndexedDB 时，`Client.save(path,{resume:true})` 先通过 Worker 的 OPFS 同步句柄写 `.part` 并在每个块/片段后持久化元数据 checkpoint；整文件 sha256 校验通过后任务标记 `complete`，用户点击“保存文件”由 `exportPending()` 通过 `showSaveFilePicker` 流式拷贝（或 Blob 下载回退）导出，导出成功才清理暂存。刷新重连后用 `listPending()` 恢复“待续传/待保存”列表；暂存与导出目标会临时占双份磁盘；
- 回退：不支持 OPFS/Worker 的浏览器自动回到原先的直接保存（FSA 或内存 Blob）；Safari/Firefox/手机端没有 `showSaveFilePicker` 时 Blob 回退大文件仍有 OOM 风险；
- 本地管理台（本节以上）与 Pages 控制台是两套入口，互不替代。

## 内嵌

管理台静态文件通过 Go `//go:embed` 内嵌进 `p2pdrive` 二进制，由 [web/console/embed.go](../web/console/embed.go) 导出 `console.FS`，在 [cmd/p2pdrive/serve.go](../cmd/p2pdrive/serve.go) 中通过 `api.Deps.ConsoleFS` 注入。`serve` 不再从工作目录或可执行文件旁查找 `web/console`：

- 内嵌文件：[web/console/index.html](../web/console/index.html)、[web/console/console.css](../web/console/console.css)、[web/console/console.js](../web/console/console.js)；
- 修改这三个文件后需要重新 `go build` 才会进入二进制；
- 响应不做 gzip 压缩，直接提供内嵌文件原始字节；
- `api.Deps.ConsoleDir` 仍保留为测试/本地定制的磁盘回退（`ConsoleFS` 优先），CLI 不使用；
- 若未注入 `ConsoleFS` 且未设置 `ConsoleDir`，`/` 返回 404 和 `management web not available: console assets not embedded`。

## 开发与验证

以下检查由 GitHub Actions 运行（本地不执行 Go/Node 测试，见 `docs/adr/001-ci-only-build.md`）：

```bash
go test ./...
go vet ./...
bash scripts/check-deps.sh
node --check web/console/console.js
```

相关测试与实现：

- [api/web_test.go](../api/web_test.go)：根路径静态托管、登录/登出、cookie 鉴权、非回环限制；
- [api/api_test.go](../api/api_test.go)：API 全流程与静态托管测试；
- [api/web.go](../api/web.go)：管理台静态托管和 `/__web/*` 接口；
- [api/static.go](../api/static.go)：旧 `/console/` 重定向；
- [web/console/console.js](../web/console/console.js)：管理台交互与 `#token` 登录。

## 相关链接

- [README](../README.md)
- [CLI 用法与参数教程](cli.md)
- [api 模块说明](../api/README.md)
- [web/console/index.html](../web/console/index.html)
- [web/console/console.js](../web/console/console.js)
- [web/console/console.css](../web/console/console.css)
- [api/web.go](../api/web.go)
- [api/web_test.go](../api/web_test.go)
- [cmd/p2pdrive/serve.go](../cmd/p2pdrive/serve.go)