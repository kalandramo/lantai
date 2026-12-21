# Workflow Foundation 验收契约

状态：**已实现并验证（本地/一次性容器验收）**。控制面路由、Temporal start outbox、PG16/JetStream/Temporal 混合运行、Bald workflow-engine 进程重启恢复和完整 `make test-containers` 均通过。生产级 Temporal HA 与生产 Capability Broker 装配仍未验证。

对应规格：[`spec/spec/workflow-foundation.md`](../spec/workflow-foundation.md)

所有命令从仓库根目录执行。需要外部 PostgreSQL/NATS 的命令必须在报告中记录实际 DSN 来源，不得记录凭证值。

| 编号 | 验收标准 | 验证方式 |
| --- | --- | --- |
| WF-01 | mixed 模式的 runtime、PG/Temporal backend router 和控制操作测试通过 | `go test ./internal/platform -run 'WorkflowRuntime|WorkflowBackendRouter' -count=1` |
| WF-02 | Run 后端绑定写入、读取和跨租户隔离通过 | `go test -tags=integration ./internal/platform -run 'TestRunBackendBindingRoundTripAndTenantIsolation' -race -count=1`，或执行 `make test-containers` |
| WF-03 | Start、Signal、Cancel、Query 使用同一 Run 后端绑定 | `go test ./internal/platform -run 'TestWorkflowBackendRouterRoutes(ExplicitBackend|ControlOperations)|TestWorkflowBackendRouterUsesPostgresDefault' -count=1`；需数据库的控制面路由用 `go test -tags=integration ./internal/platform -run 'TestWorkflowBackendRouterRoutesControlOperations' -race -count=1` |
| WF-04 | 全仓构建、vet、race、lint 与仓库门禁通过 | `make build vet structure-check dep-check tenant-isolation-check capability-lint lint test` |
| WF-05 | 从空 PG16 数据库迁移并完成工作流/平台集成验收 | `make test-containers` |
| WF-06 | 真实 workflow-engine 进程由 AppSpec/Bald 启动并在重启后恢复两类 Run | `make workflow-engine-process-containers`；需要 Docker、Temporal、PG16、JetStream，以及验收脚本所声明的环境 |
| WF-07 | Temporal receipt 提交后由 start outbox 可重试提交，重复启动保持同一 Run ID | `go test ./internal/platform -run 'TemporalWorkflowBackend|WorkflowBackendRouter' -count=1`；容器环境再执行 WF-05/WF-06 |

当前证据覆盖本地和一次性容器环境。它不自动证明生产 Temporal HA、私有化运维、真实飞书平台或生产 Capability Broker 装配。

2026-12-21 通过：`GOCACHE=/private/tmp/lantai-go-cache LANTAI_WORKFLOW_ENGINE_PROCESS=1 LANTAI_MIXED_RUNTIME_REPORT=/private/tmp/lantai-mixed-runtime-process-report.json python3 test/chaos/run_mixed_runtime.py`。该命令在临时 PG16、JetStream 与 Temporal 容器中完成 100 个混合 Run，并重启真实 Bald workflow-engine 后验证 PostgreSQL 与 Temporal 等待中的 Run 均完成。Temporal transactional start outbox 定向 PG16 `-race` 用例也通过。

## 失败和边界场景

- 未找到历史绑定时，控制操作必须回退到 PostgreSQL；跨租户查找不能看到另一租户的绑定。
- Temporal 的 `ExecuteWorkflow` 是 PostgreSQL 事务外部调用；receipt 事务持久化 start outbox command，worker 以 lease 和稳定 Run ID 至少一次重试。它提供崩溃恢复和幂等启动语义，不宣称跨 PostgreSQL 与 Temporal 的单一提交。

## 证据

执行结果记录在 `.dev/REPORT.md` 或发布报告中；本文件只保存可复现的命令和验收边界。
