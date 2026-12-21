# A5 变更单 P1-CR-37：Capability 分布式限流语义

状态：Limiter adapter 已实现并验证；production Broker 装配仍未完成。实现与验收见 `spec/spec/capability-rate-limiter.md` 和 `spec/acceptance/capability-rate-limiter.md`。

## 缺口

B2 C6 只定义 `rate_limit` 包含 `per_tenant_rps` 与 `per_run_calls`，没有说明多副本共享、突发、计数窗口或重试是否计数。进程内限流无法在多 workflow-engine 副本间执行租户级上限。

## 决议

1. `per_tenant_rps` 使用 PostgreSQL 持久化令牌桶，键为 `(tenant_id, capability name@version)`，容量等于 RPS，按数据库时间连续补充。该定义允许容量范围内的短时突发。
2. `per_run_calls` 是 `(tenant_id, run_id, capability name@version)` 的累计调用上限，不按时间窗口清零。重试和幂等结果回读都计入，因为 C6 将限流置于幂等查询之前。
3. 两种限制在单事务中扣减；任何一种拒绝时整体回滚。状态由 PostgreSQL 共享，因此所有副本和进程重启使用同一额度。零值表示该维度无限制。
4. 数据库操作从 ExecContext 获取租户和 Run；查询显式带 tenant_id 并启用 RLS。限流拒绝按 `retryable` 返回，Provider 不得被调用。

## 影响

新增 wf 限流表与 PostgreSQL Limiter adapter，不改变 `broker.Limiter` 接口或已发布 manifest 字段。此决议不启用生产 Broker 装配；Catalog、Authorizer、Budget、Limiter 单独存在仍不构成完整生产 Broker。
