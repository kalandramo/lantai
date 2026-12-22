# 场景 A 合同审查后端闭环验收

状态：已实现并验证（后端自动验收）。真实模型、解析、CRM 与飞书投递仍未验证。

## 自动验收

| 行为 | 运行验证 | 通过条件 |
|---|---|---|
| 合同审查成功并人工批准 | `make test-containers`（`TestScenarioAContractReviewApprovalRejectionAndTimeout/approved`） | Run 经过 `doc.parse@1`、固定 Agent、人工任务、批准与 `contract.update_status@3`；解析文本确实进入 Agent，终态、人工任务和 Run 事件可查询，状态更新恰调用一次 |
| 人工拒绝与超时 | `make test-containers`（同一用例的 `rejected` 与 `timeout` 子测） | 两种路径都结束且不调用状态更新；对应人工任务关闭状态和 Run 事件一致 |
| 场景重试及重复投递 | `make test-containers`（`TestScenarioAContractReviewApprovalRejectionAndTimeout/approved_retry`） | 确定性场景 Broker 中，一次瞬时失败后 PG timer 恢复同一 Capability task；重试沿用同一幂等键，测试业务写入恰一次。生产 Broker 的持久账本恢复、重复调用与重复补偿由 `TestProductionCapabilityBrokerPersistsAndReplaysCommand` 验证；该测试还通过 `engine.ExecuteCapabilityTask` 验证生产 Broker 的工作流任务接线 |
| 生产 CEL 节点数据映射 | `go test ./internal/platform -run TestWorkflowInterpreterResolvesNodeInputsAndIdempotencyExpressions` | 使用生产 `NewWorkflowInterpreter`，验证节点输出、输入变量和当前节点元数据映射到 Agent/Capability 输入与幂等键 |
| 发布版本解析 | `make test-containers`（`TestWorkflowFlowResolverPinnedVersionAndRLS`、`TestWorkflowAgentResolverLoadsPinnedTenantVersion`） | 分别从租户隔离的数据库读取指定 FlowVersion 和 AgentVersion，验证不会漂移到最新版本，也不会跨租户/工作区读取 |
| v3 输出与补偿映射机制 | `go test ./internal/capability/catalog`；`make test-containers`（`TestProductionCapabilityBrokerPersistsAndReplaysCommand`） | v3 输出 Schema 通过；Broker 从成功调用账本核验来源结果，将合同 ID 和前态映射到审批型目标；普通调用和篡改结果拒绝，重复补偿复用目标幂等键且 Provider 副作用至多一次 |
| 静态与 Go 质量门禁 | `make structure-check dep-check tenant-isolation-check capability-lint lint vet build test` | 全部退出码为 0；race test 包含全仓 Go 包 |

## 人工/外部验收边界

| 项目 | 状态 | 证据要求 |
|---|---|---|
| 本地小模型参与真实场景 A 审查并满足发布 Output Schema | 未验证 | 本地模型可能调用工具但输出不符合 schema；阶段 2 的一次小模型冒烟失败不得记为通过 |
| 真实合同解析与 CRM 写入/补偿 | 未验证 | 部署环境使用真实 Provider 验证，测试 Provider 不构成证据 |
| 飞书从合同提交至卡片/消息回执 | 未验证 | 具备可达环境后验证真实渠道；本地协议测试或 outbox 持久化不算送达 |

## 验收记录

- 2026-12-22：`make test-containers` 通过，PG16 + JetStream 集成包含 `TestScenarioAContractReviewApprovalRejectionAndTimeout`；批准、拒绝、重试批准和超时均从解析节点及固定为 Agent@3 的确定性测试解析器开始，只有批准调用状态更新。重试经持久 timer 恢复且幂等键不变；重复投递不再触发测试 Provider 写入。人工任务完成和 capability retry 恢复均将 Run 数据库状态同步为 Running；Run 事件哈希链与重放状态一致。
- 2026-12-22：同一集成门禁中，生产 Flow/Agent 解析器测试分别验证精确发布版本与租户隔离；这些解析器测试独立于场景测试中的确定性版本解析器。
- 2026-12-22：`make test-containers` 通过，生产 Broker 集成 `TestProductionCapabilityBrokerPersistsAndReplaysCommand` 验证 v3 来源结果、审批型补偿目标、普通调用拒绝、无来源账本记录和篡改结果拒绝、跨租户/Run 拒绝、重复补偿与目标幂等；审计链记录来源 Capability 和源幂等键哈希。生产 Broker 同时通过 `engine.ExecuteCapabilityTask` 接入真实工作流任务。
- 2026-12-22：生产 CEL 求值单测验证节点输出使用 `nodes.<id>.output`，Agent/Capability 输入表达式与当前节点幂等键由解释器 scope 求值。
- 2026-12-22：全仓 `make structure-check dep-check tenant-isolation-check capability-lint lint vet build test` 通过；tenant 检查 0 违规、Capability lint 0 错误，lint/vet/build 与全仓 race test 通过。
- 自动验收边界：测试模型、解析器和 CRM Provider 为确定性测试实现；结果证明后端数据流、重试、Broker 授权和持久事件语义，不证明真实 Provider、模型质量或消息送达。
- 未验证项：本地小模型满足真实场景输出 Schema、真实合同解析/CRM 写入与回滚、真实飞书投递；集成 Provider 仅用于验证 Broker 行为。
