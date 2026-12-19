# Workflow Foundation 验收契约

所有命令从仓库根目录执行。需要外部 PostgreSQL/NATS 的命令必须在报告中记录实际 DSN 来源，不得记录凭证值。

| 编号 | 验收标准 | 验证方式 |
| --- | --- | --- |
| WF-01 | mixed 模式的 runtime、PG/Temporal backend router 和控制操作测试通过 | `go test ./internal/platform -run 'WorkflowRuntime|WorkflowBackendRouter' -count=1` |
| WF-02 | Run 后端绑定写入、读取和跨租户隔离通过 | `go test -tags=integration ./internal/platform -run 'TestRunBackendBindingRoundTripAndTenantIsolation' -race -count=1`，或执行 `make test-containers` |
| WF-03 | Start、Signal、Cancel、Query 使用同一 Run 后端绑定 | `go test ./internal/platform -run 'WorkflowBackendRouter' -count=1` |
| WF-04 | 全仓构建、vet、race、lint 与仓库门禁通过 | `make structure-check dep-check tenant-isolation-check capability-lint lint test` |
| WF-05 | 从空 PG16 数据库迁移并完成工作流/平台集成验收 | `make test-containers` |
| WF-06 | 真实 workflow-engine 进程由 AppSpec/Bald 启动并在重启后恢复两类 Run | `make workflow-engine-process-containers`；需要 Docker、Temporal、PG16、JetStream，以及验收脚本所声明的环境 |

当前证据覆盖本地和一次性容器环境。它不自动证明生产 Temporal HA、私有化运维、真实飞书平台或生产 Capability Broker 装配。
