# ADR：Workflow 后端与渠道 receipt 的原子性边界

状态：**accepted**；严格跨 PostgreSQL 与 Temporal 的 receipt 原子性仍为未完成的 P1 门禁。

日期：2026-12-20

## 背景

渠道 Trigger 的 receipt、去重记录和 PostgreSQL Run 创建必须在同一数据库事务内完成。Temporal 的 `ExecuteWorkflow` 是外部系统调用，不能加入该事务。当前 mixed runtime 同时支持 PostgreSQL 和 Temporal，不能把两条路径写成同一种事务语义。

## 决策

1. PostgreSQL 后端继续在调用方事务内写入不可变后端绑定和 Run 初始状态。
2. Temporal 后端在独立数据库事务中先写入不可变后端绑定，再调用 `ExecuteWorkflow`；Temporal Workflow 通过 `StartProjection` Activity 在 PostgreSQL 事务中建立 Run 投影。
3. 稳定 Run ID、唯一绑定和 Temporal 拒绝重复启动用于抑制重试重复；它们不等价于 receipt 与外部 Workflow 的原子提交。
4. 在完成提交后启动、补偿或专用 outbox 方案前，Temporal 路径标记为“已决定但未完成”，不得写成生产 receipt 原子性已验证。

## 影响

控制操作可以依靠不可变绑定路由到同一后端，Temporal 的业务投影仍受租户事务保护。渠道 receipt 在 Temporal 外部调用失败或进程崩溃时，需要依赖后续重试和幂等策略；生产启用前必须补齐恢复演练与原子性门禁。

## 依据

- [`spec/spec/workflow-foundation.md`](../spec/workflow-foundation.md)
- [`spec/acceptance/workflow-foundation.md`](../acceptance/workflow-foundation.md)
- [`docs/changes/P0-CR-27-channel-trigger-delivery.md`](../../docs/changes/P0-CR-27-channel-trigger-delivery.md)
