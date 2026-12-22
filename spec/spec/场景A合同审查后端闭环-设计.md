# 场景 A 合同审查后端闭环

状态：已决定但未完成。确定性场景链路（解析、固定 Agent、人工批准/拒绝/超时、批准后状态更新）及 P1-CR-40/41 补偿授权均已通过 PG16/JetStream 集成验证；阶段 3 整体仍未完成。本文件不代表真实飞书、CRM 或模型 Provider 已接入。

## 一、产品需求

固定租户提交合同后，平台启动一个版本固定的工作流：解析合同文本、由有界 Agent 进行审查、按确定性 DSL 分支进入人工审批；批准后以稳定幂等键更新合同状态并保留补偿所需的前态，拒绝或超时则结束为相应结果。所有结果都可通过租户内 Run、事件、人工任务、Capability 调用和审计记录解释。阶段 3 的“回执”定义为持久化的工作流结果/审计记录；真实飞书卡片发送属于未验证的外部交付边界。

输入至少包含租户已授权的 `contract_id`、`file_id` 和合同状态/风险所需字段。解析结果、Agent 结论和人工决定不可直接指定跳转目标；仅 DSL `switch`/`when` 决定分支。人工任务拒绝与超时不执行状态更新。重复触发和 Worker 重投不产生重复业务写入。

## 二、设计取舍

工作流继续使用现有 `internal/workflow/engine` 的 Run、task lease、Interpreter、Agent Runtime、human task、outbox 与 Broker；不另造平行编排器。测试环境用确定性模型和 Provider 证明行为，Provider 仅在测试注册，不能冒充真实 CRM、解析服务、知识库或飞书联调。

已发布 `contract.update_status@2` 输入/输出不足以通过 B2 §2.1 的补偿映射；按 P1-CR-40 保留 v2 原样，追加 `contract.update_status@3`，输出 `contract_id` 与 `previous_status`，通过 JSON Pointer 映射给 `contract.revert_status@2`。新 FlowVersion 固定引用 v3。业务写入仍须经过 Broker，补偿必须从原成功结果映射，不能由工作流伪造旧状态。

稳定幂等键由 Run 与 Capability 节点确定性生成，并跨重试保持不变。租户身份、固定策略版本、预算和 deadline 由 Run 执行上下文传递；业务 SQL 逐租户过滤并受 RLS。审查结果由 DSL 映射为有限枚举后走 switch，不接受 Agent 输出任意 goto。

## 三、实现契约

纵向链路固定为：提交/触发输入 → `doc.parse@1` → Agent 固定版本审查（可通过 Broker 调用 `kb.search@1`）→ DSL 确定性分支 → human task → 批准时 `contract.update_status@3` → 成功/拒绝/超时终态与持久化结果。每个副作用调用有幂等键；状态更新 v3 必须返回满足输出 Schema 的 `ok`、`contract_id`、`previous_status`。

发布版本不可修改。测试覆盖成功、拒绝、重复投递、重试恢复、人工超时、Broker 输出校验及状态更新补偿映射；人工任务完成后必须在同一事务内将持久 Run 状态恢复为 running，避免快照与 worker claim 不一致。验证至少包含 PostgreSQL/JetStream 容器集成和仓库 Go 门禁。触发器接入和真实外部 Provider 的部署环境联调单独标注，不以确定性测试替代。

假设：阶段 3 的当前可交付边界是后端执行与持久化回执，真实飞书出站发送尚无可用生产能力；真实 CRM 与文档解析服务也未接入。若阶段验收要求真实交付，这些边界必须在对应环境另行验证。
