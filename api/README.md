# api — 本地管理面（HTTP JSON + SSE + 管理台托管）

> 相关文档：[README](../README.md) · [管理台文档](../docs/web-console.md) · [CLI 用法与参数教程](../docs/cli.md) · [serve 接线](../cmd/p2pdrive/serve.go) · [管理台源码](../web/console/index.html)

职责：本机唯一管理面；`/api/*` + `/` 管理台静态（`ConsoleFS` 内嵌资源，或测试用 `ConsoleDir` 非空时）；不做 WS admin；仅提供下载为 attachment 的条目下载路由（强制 `Content-Disposition: attachment`），不做 inline 预览/转码路由。
实现见 [`api/web.go`](web.go)、[`api/static.go`](static.go)、[`api/routes.go`](routes.go)、[`api/server.go`](server.go)。
依赖：只 import `core` + 标准库。与 identity/blob/library/transfer/net+rpc 的耦合全部走 `Deps` 里的消费方端口
（其它模块合流前 api 必须能单独过 CI；合流后由 cmd 侧 adapter 对接）。

## 接口
- `New(Deps) *Server`；`Handler() http.Handler`；`Serve(ctx) error`（优雅关；非回环监听且 `Token==""` → 直接报错）
- Deps 端口：`Key{NodeID}`、`Gate{IssueToken}`、`Store{Put,PutRef,Open}`、`Lib`（合集/`SafeDest`，可选 `ScopeValidator{ValidScope}`）、
  `TokenRevoke`（可选 `TokenRevoker{RevokeToken}`，`*identity.Gate` 直接满足）、
  `Transfer{Save,List,Cancel,Wait}`、`Remote{Resolve}`（D3 远端链路：ParseInvite→Dial→rpc hello→ShareGet→FindEntry）
- 事件：`Hub`（`NewHub` / `Subscribe` / `Publish`，非阻塞，满则丢）；`Deps.Hub` 或 `Server.Hub()`
- 鉴权：`Token!=""` → `Authorization: Bearer` 或 `?token=`（常量时间比较；`?token=` 成功一次后下发 `pd_admin` cookie，
  供管理台子资源/同源 fetch 复用）；`Token==""` → 仅回环 RemoteAddr，否则 403
- 管理台登录：管理台页面 `/` 本身不要求鉴权（这样设置 token 时浏览器能先打开登录框），登录调用 `POST /__web/login` 验证后下发 HttpOnly + SameSite=Strict 的 `pd_admin` cookie；管理台支持 `/#token=<admin-token>`（fragment 不发送到服务端，读取后立即从地址栏移除）以及兼容的 `?token=`；所有 `/api/*` 仍由上面的鉴权保护

## 路由
- `GET /api/node` · `POST /api/ingest`（raw body + `?collection=&path=`；或 `Content-Type: application/json` 的 `{localPath,collection?,path?}`）
- `GET /api/collections` · `GET/PUT/DELETE /api/collections/{name}` · `GET /api/collections/{name}/download?path=<entry-path>` · `POST /api/share/token`
  - `POST /api/share/token` 入参 `{scope, ttlSec}`：`scope` 必填（不再默认 `all`，签发前经 `Lib.ValidScope` 校验）、`ttlSec` 必须 `1..315360000`（10 年，不再签发永不过期 token）；回包 `{token, uri}`（v2 token）。
  - `POST /api/share/token/revoke` 入参 `{token}`：立即吊销（空 → 400，成功 → 204），之后该 token 的 hello 一律 401，持久化到 `<storage>/revoked-tokens.txt`。
  - 下载路由从 `Store.Open` 流式输出（CAS / ref / chunked manifest 透明兼容），强制 `Content-Disposition: attachment` + `application/octet-stream`，带 `Content-Length`、`Accept-Ranges: bytes`，支持 `HEAD` 和单段 `Range`（断点续传）；只读，不删除节点存储中的源文件
- `GET/POST /api/transfers` · `GET/HEAD /api/transfers/{id}/download` · `DELETE /api/transfers/{id}` · `GET /api/events`（SSE，`data: {...}\n\n` + 25s `: ping`）
  - transfer 下载路由仅在任务 `state=done` 时读取 `dst` 文件流式输出（attachment + Range/HEAD），只读、不删除本地目标文件
- `GET /`（`ConsoleFS` 非空时；管理台静态页面内嵌在二进制中，无需先带 token；界面源码见 [`web/console/index.html`](../web/console/index.html)）
- `GET /__web/session` · `POST /__web/login` `{token}` · `POST /__web/logout`（管理台登录/会话 cookie，实现见 [`api/web.go`](web.go)）
- `GET /console/`（旧路径，保留兼容；经过鉴权后 301 重定向到 `/`，实现见 [`api/static.go`](static.go)）
- 错误：`{"error":{"code","msg"}}`；BAD_REQUEST→400 UNAUTHORIZED→401 NOT_FOUND→404 RANGE→416 UNSUPPORTED→422 INTERNAL→500

## 接线（cmd/p2pdrive/serve.go）
```go
api.New(api.Deps{Key: key, Gate: gate, TokenRevoke: gate, Store: store, Lib: lib, Transfer: tmAdapter{tm}, Remote: resolver,
    NodeInfo: func() api.NodeStatus { ... }, Token: adminToken, ConsoleFS: consoleweb.FS})
```
- `Key`/`Gate`/`Store`：`*identity.Key` / `*identity.Gate` / `*blob.Store` 直接满足端口，无需 adapter；`Gate` 同时满足 `TokenRevoker`
- `Lib`：`apiLibrary{Library: lib}`（内嵌 `*library.Library`，自动满足 `ScopeValidator`）
- `ConsoleFS`：从 [`web/console/embed.go`](../web/console/embed.go) 的 `console.FS` 注入内嵌管理台资源；测试可改用 `ConsoleDir`
- `Lib`：adapter 转发 `SafeDest`；可选实现 `CollectionUpdatedAt(name) time.Time` 回填 `updatedAt`
- `Transfer`：adapter 把 `transfer.Job`/`[]transfer.Job` 转成 `api.Job`/`[]api.Job`（字段同构，可直接转换）
- `Remote`：adapter 实现 `Resolve(ctx, uri, path) (api.PeerEntry, error)`：`identity.ParseInvite` → `net.New`+`Dial`
  → `rpc.Dial(token)` → `ShareGet` → `transfer.FindEntry`；`Release` 关 rpc client / session / link
- 事件：`hub := api.NewHub()`；`transfer.Options{Sources: ..., OnEvent: func(e transfer.Event) { hub.Publish(e) }}`
- `POST /api/transfers`：`Resolve` → `Lib.SafeDest(out, entry.Path)` → `Transfer.Save`（`context.WithoutCancel`）→
  后台 `Transfer.Wait` 后调 `Release` 恰好一次；路由失败时 `Release` 也恰好一次

## 测试
`go test ./api/`（只在 CI 跑；测试见 [`api/api_test.go`](api_test.go)、[`api/web_test.go`](web_test.go)）：ingest→collections→token 流程、JSON ingest、鉴权（401/403/200/cookie）、
SSE 收一条进度、transfers 全流程 + Release 一次、非回环无 token 拒启、优雅关、管理台根路径静态托管 + 登录/cookie 流程。使用说明见[管理台文档](../docs/web-console.md)。