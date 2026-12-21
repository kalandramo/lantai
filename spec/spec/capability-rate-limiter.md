# Capability 限流规格

状态：已决定但未完成生产 Broker 装配。

## 契约

- `rate_limit.per_tenant_rps` 是同一租户、同一 `name@version` 在所有 workflow-engine 副本间共享的速率上限。采用容量等于 RPS 的连续补充令牌桶；数据库时间为准，首次调用可突发至桶容量。值为 0 表示不限制。
- `rate_limit.per_run_calls` 是同一租户 Run、同一 `name@version` 生命周期内的累计 Broker 调用次数上限。每次通过鉴权和预算、到达 C6 限流步骤的请求都计数，包含重试和幂等结果回读；值为 0 表示不限制。
- 两个限制在一个 PostgreSQL 事务中原子更新。任一限制拒绝时，另一个限制的扣减随事务回滚。并发请求由数据库行级冲突串行化，多副本共享状态。
- 缺少 ExecContext、租户或受限场景所需的 Run ID 时 fail closed。限流拒绝映射为 C6 `retryable`，不调用 Provider。
- 桶与 Run 计数按租户 RLS 隔离。能力版本是状态键的一部分；新版本拥有独立额度。

## 验收

- PG16 并发调用不能突破租户令牌桶或 Run 累计上限。
- 等待后按数据库时间补充令牌，补充量不超过桶容量。
- Run 上限拒绝不消耗租户令牌；租户限流拒绝不增加 Run 计数。
- 两个租户互不可读写；tenant 与 Run 关联由复合外键约束。
- 进程重建后额度不重置；不同能力版本隔离。
- 零值不创建数据库状态；负数由 manifest 校验拒绝。
