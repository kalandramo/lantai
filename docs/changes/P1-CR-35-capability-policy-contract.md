# A5 变更单 P1-CR-35：Capability Broker 策略契约

状态：已批准（用户于 2026-12-21 授权由 Codex 决策）。本单批准 C13 v1 最小策略边界，实施状态见 `spec/spec/capability-policy.md` 与 `spec/acceptance/capability-policy.md`。

## 冲突与证据

- A1 §9.3 要求 Broker 负责策略判定，包含 RBAC、ABAC、数据密级和审批；A1 §12.2 要求 RBAC、ABAC、能力级策略叠加，任一 Deny 即拒绝，并以 CEL 表达属性条件。
- B2 lower contracts § cp.policies 只定义了 `document jsonb`，并明确写明 document 结构由 C13 定义；表当前主键为 `(policy_id, version)`，没有把租户列纳入唯一键。
- `docs/overview.md` 将 C13“权限与策略详细设计”列为计划中。当前 `broker.Authorizer` 端口需要做出允许/拒绝决定，但没有已批准的策略文档、合并规则或审批证据格式。
- `ExecContext.PolicyVer` 已随 Run 固定保存；但它是一个不透明字符串，尚无已批准的策略快照/组合版本解析规则。

## 影响

直接填入 Authorizer 或 `cp.policies.document` 结构会自行决定默认授权、规则冲突、CEL 可见属性、审批有效性和策略升级语义。该选择会影响 Capability、Run 执行上下文、数据库主键/RLS、缓存和审计，不能仅靠测试实现来定。

## 裁决（C13 v1 最小边界）

1. **默认拒绝**：无适用 Allow、策略缺失/版本无法解析、表达式求值失败、主体或资源属性缺失、审批证据无效时均拒绝。任何适用 Deny 覆盖 Allow；Agent 白名单与 manifest 限制继续作为额外上限。
2. **表达式范围**：v1 只支持仓库批准的 CEL 子集；属性来源仅限从可信 `ExecContext`、已解析的 Capability manifest 和明确声明的资源属性构成的只读环境。v1 不引入 OPA/Rego 执行器。
3. **版本语义**：`PolicyVer` 使用规范格式 `<policy_id UUID>@<positive version>`，指向一个租户级不可变策略集合。Run 创建时解析并绑定该版本；后续调用按绑定版本读取，更新策略只追加版本，不改写既有版本。
4. **租户键和 RLS**：`cp.policies` 以 `(tenant_id, policy_id, version)` 唯一标识并启用租户 RLS；所有读取显式带 tenant_id。需要从已有部署升级时，迁移必须先处理现存跨租户同 ID 记录。
5. **审批证据**：策略只声明某调用是否需要审批；允许调用还必须带可验证、绑定租户/Run/主体/能力/参数摘要/策略版本且未过期的一次审批证据。当前仓库没有已批准的证据模型，因此 C13 v1 的 Authorizer 对策略或 manifest 要求审批的调用一律拒绝；审批证据接口须另走 A5 决策。

## 实施范围

- `cp.policies` 主键调整为 `(tenant_id, policy_id, version)`，读取同时显式限定租户和 RLS。
- 策略文档包含版本化规则列表；每条规则有 `effect`、能力精确引用、CEL `when` 表达式和可选 `requires_approval`。只允许对 `ExecContext` 与 manifest 暴露的只读属性求值。
- 该表的已发布策略版本只允许 INSERT；UPDATE/DELETE 由数据库触发器拒绝。
- 审批证据、动态资源属性提供器和完整 RBAC 主体关系模型不在本次获批实现范围内；缺失输入按拒绝处理。

## 当前实现状态（2026-12-21）

- 已实现平台层 PostgreSQL Authorizer、CEL v1 评估、策略表租户复合主键和策略版本不可变迁移。
- Authorizer 单测和 PG16 + JetStream make test-containers（含 race）通过；完整验收逐项见 spec/acceptance/capability-policy.md。
- 未完成 workflow-engine 生产 Broker 装配。仓库当前没有生产 Catalog、Limiter、Provider、InvocationLedger 和 Auditor 实现，不能将 Authorizer 单独视为完整 Broker。

## 验收方向

- 单元验收覆盖默认拒绝、Deny 覆盖 Allow、CEL 输入边界、求值失败拒绝、白名单/manifest 上限、审批证据绑定与过期。
- PG16 验收覆盖租户复合键/RLS、不可变策略版本、跨租户不可见与旧版本可读取。
- workflow-engine 的 PG 与 Temporal 路径均通过真实 Broker 调用与进程重启恢复；缺任一必需依赖时启动或调用必须 fail-closed。
- 持续验收按 `spec/acceptance/capability-policy.md` 执行；策略存储接通后再据此扩展 production Broker assembly。
