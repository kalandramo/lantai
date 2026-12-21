# P1-CR-38：生产 Capability Broker 闭环

状态：已实现并验证（本地 PG16/JetStream 与 Temporal mixed runtime）；第三方 Provider 和真实业务连接仍计划后续阶段接入。

## 决策

- workflow-engine 在 PostgreSQL 连接建立后由 internal/platform 构造生产 Broker；PostgreSQL worker 与 Temporal worker 共用该实例。
- Provider 通过 manifest 的 (type, ref) 显式注册。未注册 Provider 拒绝调用并保留 Broker 的错误与审计路径。
- 从 Bald bootstrap 移除 acceptance-only Broker。旧环境变量不再影响生产装配。
- Capability 成功与拒绝审计写入 aud.audit_events 的租户哈希链；审计 payload 不含原始输入、输出或原始 idempotency key。
- 审计表和链头表新增 tenant RLS。事件写入和 chain head 更新在同一事务中完成。
- 命令在调用 Provider 前取得持久 ledger claim，成功结果由 fencing token 保护；重复调用重放已校验结果。
- 补偿输入映射遵循 P1-CR-39 的 RFC 6901 JSON Pointer 规则。

## 验证

- make test-containers：PG16 + JetStream 全集成测试和 race detector 通过，包含真实 workflow capability task 经生产 Broker、命令重放、审计哈希链、事务回滚与 RLS。
- make workflow-engine-process-containers：Temporal mixed runtime 与 Bald workflow-engine 真实进程验收通过；验收进程设置旧 acceptance-only 环境变量仍由生产 Broker 工厂装配。
- make structure-check dep-check tenant-isolation-check capability-lint lint test build vet：通过。
- git diff --check：通过。

## 边界

当前应用 bootstrap 使用空 Provider 注册表，因此尚未连接 CRM、文档解析或知识库外部服务；未注册能力保持拒绝。实际 Provider 和相应密钥/网络控制由合同场景阶段落地。容器通过不代表目标私有化环境、外部安全评估或合规认证通过。
