# 6 个 agent 的独立 prompt（branch 1214 · p2p drive）

每个 agent 一份文件，单独发（可同时发）：

| # | 文件 | 角色 | 分支 |
|---|---|---|---|
| 1 | `01-integrator.md` | Integrator（主控，合流权） | `1214` |
| 2 | `02-lane-a-net-identity.md` | Lane A · net + identity | `1214/net` |
| 3 | `03-lane-b-storage.md` | Lane B · blob + library | `1214/storage` |
| 4 | `04-lane-c-protocol.md` | Lane C · rpc + transfer | `1214/drive` |
| 5 | `05-lane-d-api.md` | Lane D · api（+ console） | `1214/api` |
| 6 | `06-lane-e-web.md` | Lane E · web/sdk + panel | `1214/web` |

- 用法：D0 已由 Integrator 跑完并 push 到 `1214`（core / net.iface / memnet / check-deps / ci.yml / wire.md / cmd 骨架）；**5 条 Lane 可同时开**，各自读对应文件执行。
- 契约以仓库根 `约定.md`、`docs/spec/modules.md`、`时间表.md` 为准；**本地不 build，全部编译/测试走 GitHub Actions workflow `ci`**（用户 2026-12-22 约束）。