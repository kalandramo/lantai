# ADR：Workflow 后端与渠道 receipt 的原子性边界

状态：**accepted**；P1 receipt 恢复机制已实现，容器级崩溃验收待执行。

日期：2026-12-20

## 背景

渠道 Trigger 的 receipt、去重记录和 PostgreSQL Run 创建必须在同一数据库事务内完成。Temporal 的 `ExecuteWorkflow` 是外部系统调用，不能加入该事务。当前 mixed runtime 同时支持 PostgreSQL 和 Temporal，不能把两条路径写成同一种事务语义。

## 决策

1. PostgreSQL 后端继续在调用方事务内写入不可变后端绑定和 Run 初始状态。
2. Temporal 后端在调用方事务中写入不可变后端绑定和 `wf.temporal_start_outbox` start command；事务提交后由可重试 worker 调用 `ExecuteWorkflow`。
3. 稳定 Run ID、唯一绑定、outbox lease 和 Temporal 拒绝重复启动共同提供至少一次提交与幂等恢复。进程可在数据库提交、外部启动和 outbox 状态更新的任意边界崩溃，后续 worker 都会重试同一 Run ID。
4. `wf.temporal_start_outbox` 与 `wf.trigger_inbox` 使用同一 receipt 事务；Temporal Workflow 仍通过 `StartProjection` Activity 在 PostgreSQL 事务中建立 Run 投影。

## 影响

控制操作可以依靠不可变绑定路由到同一后端，Temporal 的业务投影仍受租户事务保护。渠道 receipt 在 Temporal 外部调用失败或进程崩溃时由 start outbox 恢复；外部 Temporal 与 PostgreSQL 仍不是跨系统的单一提交，而是持久命令加幂等重试语义。

## 依据

- [`spec/spec/workflow-foundation.md`](../spec/workflow-foundation.md)
- [`spec/acceptance/workflow-foundation.md`](../acceptance/workflow-foundation.md)
- [`docs/changes/P0-CR-27-channel-trigger-delivery.md`](../../docs/changes/P0-CR-27-channel-trigger-delivery.md)
