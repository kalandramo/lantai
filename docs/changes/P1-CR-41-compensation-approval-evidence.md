# P1-CR-41：Saga 补偿的审批证据与授权路径

状态：已裁决并实施（2026-12-22，按用户授权由实现方决策）。级别：L2（Capability 授权与 Saga 补偿运行时契约）。

## 冲突与证据

1. A1 §7.7 要求 Run 失败或取消时，工作流按逆序执行已成功节点的补偿。C6 §2.1 要求补偿能力仍由 Broker 调用并通过自身输入 Schema。
2. 已发布 `contract.revert_status@2` 是 `side_effect: command`、`risk: medium`、无自身 `compensate`、`requires_approval: true`。其输入契约满足 P1-CR-40 的映射目标。
3. 当前 `CapabilityPolicyAuthorizer` 在 manifest 或 policy rule 要求审批时一律 fail-closed，错误为 `approval evidence model unavailable`；仓库没有可供 Broker 验证的审批证据存储/模型。
4. PG16 生产 Broker 集成测试使用真实 v3 manifest schema 与幂等账本时，补偿映射可构造 `{contract_id, previous_status}`，但调用现有 `contract.revert_status@2` 被 policy_denied 拒绝。测试 Provider 不应绕过该拒绝。

## 决议与实现

采用 Broker 专用的补偿授权入口，不增加公开 Invoke 的授权旁路，也不修改已发布 manifest v2。Broker 将来源 Capability、manifest、成功结果、固定目标、映射输入和确定性目标幂等键组成补偿请求；生产策略授权器按 tenant_id、run_id、source capability、source idempotency key 读取成功调用账本，并比较保存结果、来源 manifest 的补偿目标和当前目标。普通 Invoke 没有该请求，不能满足 manifest 或策略的 `requires_approval`。

证据以既有成功调用账本为来源，不另建可伪造的授权表。目标调用仍经过 Broker 的策略（显式 deny 继续优先）、预算、限流、输入/输出 Schema、幂等账本、审计和 Provider 管线。目标键固定为 Run、Node 和目标 Capability 的组合；重复/并发重试复用该键并由目标调用账本保证 Provider 副作用至多一次。补偿审计事件保存来源 Capability 引用与目标幂等键摘要，可沿租户审计链追溯。读取账本时显式限定 tenant_id 与 run_id，并设置租户 RLS 上下文。

## 验收要求

- 合法成功的原 command 可按 immutable compensation mapping 发起匹配补偿；补偿 Provider 收到准确映射输入。
- 无原成功记录、跨租户/Run、修改结果、目标 Capability 不匹配或普通 Invoke 均被拒绝并审计。
- 补偿沿用 Broker 的幂等账本、预算、限流和目标输入/输出 Schema 校验；并发重试不得重复外部副作用。
- PG16 集成测试覆盖成功、普通 Invoke 拒绝、缺失成功账本记录、跨租户/Run 拒绝、修改结果拒绝、补偿重试单次副作用、来源审计字段及 tenant-scoped ledger lookup。

## 与阶段 3 的关系

P1-CR-40 的 v3 manifest 与输出映射、P1-CR-41 的生产授权路径均已实现；PG16 + JetStream 集成验证通过。真实外部 CRM 副作用仍未接入，不能据此声称外部状态已真实回滚。
