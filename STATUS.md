# STATUS · Lane C (rpc + transfer)

- D0（昨天）：只读等 Integrator 骨架（core / net.iface / memnet / CI）。
- 今天：`rpc/` 4 方法（memnet + fake 依赖）+ `transfer/` .part 续传 / sha 校验 / 取消 / 进度 + README + 合约测试。
- 卡点：无。下一步：合入 blob / library / identity 后把 Deps 对齐具体类型，补真 store 联调与安全硬测试。