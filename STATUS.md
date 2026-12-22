# STATUS · Lane D (api)
- 已完成: D1–D5 api 包（node/ingest/collections/share/token/transfers/events + 鉴权 + SSE Hub + console 静态托管）+ web/console 四屏 + httptest
- 设计: api 只 import core；identity/blob/library/transfer 经 Deps 消费方端口注入（cmd 侧 adapter 对接，见 api/README.md）
- 待办: 等 A/B/C 合流后由 cmd 接线 `Remote`/adapter；无阻塞