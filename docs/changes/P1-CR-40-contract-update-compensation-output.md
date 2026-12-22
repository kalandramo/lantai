# P1-CR-40 变更单草案：合同状态更新 Capability 补偿输出契约

状态：已批准并实施（用户于 2026-12-22 授权按最优解完成阶段 3）。级别：L2（已发布 Capability 的追加版本及业务数据契约）。

## 冲突与证据

1. A1《架构设计》§7.2 与 B1《管理与需求包》场景 A 使用 contract.update_status@2，示例输入含 id、status、risk。
2. 仓库已发布 capabilities/contract.update_status.v2.yaml 的输入 Schema 只接受 contract_id、status；输出 Schema 只声明可选 ok，且 additionalProperties: false。
3. 同一 manifest 将补偿指向 contract.revert_status@2。该补偿输入要求 contract_id、previous_status；B2《下层契约》§2.1 要求补偿映射读取原成功 Provider 输出中由输出 Schema 声明的字段。
4. 因而 Provider 无法通过 v2 输出 Schema 返回 contract_id、previous_status，Broker 也无法从成功结果构造满足补偿输入 Schema 的对象。P1-CR-39 已指出真实合同 Provider 输出字段与新版本 manifest 尚待阶段 3。

## 决议

- 保持已发布的 contract.update_status@2 与 contract.revert_status@2 不变。
- 追加 contract.update_status@3：输入字段为 contract_id、status、risk；输出字段为 ok、contract_id、previous_status，全部由 Schema 显式声明。
- v3 的补偿引用指向现有 contract.revert_status@2，并用 JSON Pointer 映射 /contract_id 与 /previous_status。合同状态 Provider 成功时须回传更新前状态，以支持 Broker 依 C6/P1-CR-39 规则补偿。
- 场景 A 的新增 FlowVersion 使用 contract.update_status@3，不修改既有 FlowVersion、AgentVersion 或 manifest。A1/B1 场景示例及 B2 capability 清单同步到 v3 字段形状。
- 本变更只定义可验证的 Capability 数据契约，不宣称已接入真实 CRM。阶段 3 可用确定性集成测试 Provider 验证 Broker、幂等账本和补偿闭环；真实 Provider 和 CRM 部署环境另标未验证。

## 实施与验证

新增不可变 v3 manifest；更新 capability 清单和场景示例；增加生产 Broker 集成用例，验证输出 Schema、补偿映射、幂等重放及 tenant scope。不得改写 v2 manifest，也不得让测试 Provider 进入生产装配。

静态 manifest 检查及目录解析/输入输出 Schema 测试通过。生产 Broker PG16 集成验证了真实 v3 Schema、稳定幂等重放以及向同形补偿目标的前态 JSON Pointer 映射。

阶段 3 集成同时发现：实际目标 `contract.revert_status@2` 的 `requires_approval: true` 被当前 Authorizer fail-closed 拒绝（approval evidence model unavailable），因此真实 v3→revert@2 补偿尚未通过。此授权契约冲突已按 A5 记录在 P1-CR-41；在其裁决与实现前不得报告补偿闭环完成。
