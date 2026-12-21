# 生产 Capability Broker 装配验收

状态：已实现并验证（本地自动化验收通过；阶段性用户验收待进行）。

## 验收标准

| ID | 标准 | 验证方式 | 状态 |
| --- | --- | --- | --- |
| PCB1 | workflow-engine 生产启动装配非空 Broker，PostgreSQL 与 Temporal worker 使用同一 Broker；acceptance-only 环境变量不影响生产装配 | Bald 进程容器验收及 workflow runtime 组件测试通过 | 已实现并验证 |
| PCB2 | Broker 端口由 PostgreSQL 适配器构造；Provider 未注册时调用 fail closed，Provider 未被调用 | PG16 生产 Broker 集成测试与 Provider Registry 单测通过 | 已实现并验证 |
| PCB3 | 真实 workflow task 通过固定策略、预算、限流、Schema 和 Provider；结果带审计引用 | PG16 + JetStream 集成测试执行真实 workflow capability task 并检查 Run 与审计结果 | 已实现并验证 |
| PCB4 | 同 key 同输入的重复命令最多调用 Provider 一次；重建 Broker 后复用持久成功结果 | PG16 生产 Broker 集成测试覆盖重复调用；持久 ledger 集成测试覆盖成功结果重放 | 已实现并验证 |
| PCB5 | 同 key 的输入、principal 或 PolicyVer 冲突被拒绝；旧 fencing token 不能覆盖新 claim | Invocation Ledger PG16 集成测试覆盖三类冲突和旧 token 拒绝 | 已实现并验证 |
| PCB6 | Provider 结果未知只按原 key 恢复，不生成新 key 重放命令 | Broker 故障分类单测与 Ledger PG16 集成测试覆盖 outcome_unknown 的原 key 恢复 | 已实现并验证 |
| PCB7 | 成功/拒绝事件进入租户哈希链；审计失败回滚写入并按副作用 fail closed | PG16 集成测试检查 seq、prev_hash、hash、RLS、事务回滚和命令 outcome_unknown | 已实现并验证 |
| PCB8 | 补偿输入字段用 RFC 6901 JSON Pointer 从原 Provider 结果映射；缺失/非法字段 fail closed | Mapper 单测及生产 Broker 补偿集成调用通过 | 已实现并验证 |
| PCB9 | 业务 SQL 显式 tenant 过滤并受 RLS 保护，依赖方向符合 C15 | `make structure-check dep-check tenant-isolation-check capability-lint` 通过 | 已实现并验证 |
| PCB10 | Go 与容器集成门禁通过，外部 Provider/目标部署限制有记录 | `make lint test build vet test-containers` 和 `git diff --check` 通过；边界见下文 | 已实现并验证 |

## 人工验收

1. 在仅含测试租户的 PostgreSQL 环境启动 workflow-engine，分别设置和不设置 `WORKFLOW_ENGINE_ACCEPTANCE_BROKER`，确认 Broker 装配相同。
2. 触发一个使用测试 Provider 的命令 Run，确认 Run 成功并能从审计事件读到租户、Run、主体、策略版本、能力引用和结果类别。
3. 对同一 Run 重复投递相同 key，确认返回已存结果且 Provider 只执行一次。
4. 使用另一个租户查询测试租户的 ledger、限流和审计记录，确认 RLS 无法读出或改写。

## 验收限制

测试 Provider 只证明生产 Broker 的调用链，不证明合同 CRM、文档解析、知识库或第三方 Provider 已实现。容器集成通过也不代表 K8s、生产 RPO/RTO、外部安全评估或合规认证通过。
