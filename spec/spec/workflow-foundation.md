# Workflow Foundation：PG/Temporal 混合执行

状态：**已实现**（控制面和 Temporal start outbox 已完成；容器级崩溃验收待执行）。

## 目标

同一个 workflow runtime 可以同时启动 PostgreSQL Worker 和 Temporal Worker。每个 Run 在创建时选择并永久绑定一个执行后端，后续 Signal、Cancel、Query 必须回到该 Run 的后端。迁移前创建且没有绑定记录的历史 Run 兼容到 PostgreSQL。

## 实现契约

1. `LANTAI_WORKFLOW_BACKEND` 支持 PostgreSQL、Temporal 和 `mixed`；mixed 模式可用 `LANTAI_WORKFLOW_DEFAULT_BACKEND` 指定缺省后端。
2. `wf.run_backends` 由 migration `0015_wf_run_backends` 创建，按 `(tenant_id, run_id)` 唯一绑定，并启用租户 RLS。
3. Run 启动通过 `StartRequest.execution_backend` 或 Trigger 配置选择后端。PostgreSQL 后端在同一数据库事务中写入绑定并初始化 Run；Temporal 后端在同一 receipt 事务写入不可变绑定和 `wf.temporal_start_outbox`，由可重试 worker 调用 `ExecuteWorkflow`，再由 `StartProjection` Activity 在 PostgreSQL 事务中建立 Run 投影。
4. `WorkflowBackendRouter` 在控制操作前读取当前 ExecContext 的租户和 Run 绑定；不能从请求参数单独传入租户身份。
5. Temporal worker 的工作流历史由 Temporal 持久化；业务状态和审计投影由受租户保护的 PostgreSQL Activity 更新，Temporal 的 Query 控制操作直接读取 Temporal Workflow Query 返回的 RunView。

## 已知边界

Temporal 的外部 `ExecuteWorkflow` 调用无法加入渠道 receipt 所在的 PostgreSQL 事务。当前实现用同一事务内的 durable start command、lease、稳定 Run ID 和 Temporal 的重复启动语义提供至少一次恢复；这不宣称跨 PostgreSQL 与 Temporal 的单一提交。该边界与恢复契约由 [`spec/adr/workflow-backend-receipt-atomicity.md`](../adr/workflow-backend-receipt-atomicity.md) 记录。

## 关联来源

- [`docs/changes/P0-G2-workflow-backend.md`](../../docs/changes/P0-G2-workflow-backend.md)
- [`docs/p0-foundation-stage.md`](../../docs/p0-foundation-stage.md)
- [`docs/decisions-log.md`](../../docs/decisions-log.md)
- [`migrations/0015_wf_run_backends.up.sql`](../../migrations/0015_wf_run_backends.up.sql)
