# 有界 Agent 运行时

状态：已实现并验证。阶段 2 的设计基线，运行证据以配套验收文档和阶段变更记录为准；真实模型供应商与场景 A 链路属于后续阶段。

## 术语表

| 中文 | 英文缩写 | 英文全称或说明 |
|---|---|---|
| 智能体 | Agent | 受工作流预算、能力白名单和输出结构限制的模型活动 |
| 智能体定义 | AgentDef | 发布后不可变的智能体配置版本 |
| 执行上下文 | ExecContext | Run 固定的租户、主体、策略、预算和截止时间 |
| 能力代理 | Capability Broker | 能力鉴权、预算、限流、幂等和审计的唯一入口 |
| 模型供应商接口 | Model Provider | 由平台装配注入的模型请求实现 |
| 结构化输出定义 | JSON Schema | 描述 JSON 数据结构的标准 |
| 工作流定义语言 | DSL, Domain-Specific Language | 决定确定性节点和分支走向的流程定义 |
| 追踪标识 | TraceID | 关联一次执行中各步骤的标识 |
| 幂等键 | Idempotency Key | 重试时保持稳定、用于去重的调用标识 |
| 纵向切片 | Tracer Bullet | 可独立运行和验收的一条端到端功能路径 |

## 一、产品需求

### 概述

补齐工作流 `agent` 节点的执行路径，让发布版本固定的 Agent 在明确的步数、令牌、费用、工具次数和截止时间内调用模型；如需工具，必须经 Capability Broker。执行结果满足输出 Schema，并以追加式工作流事件记录可复盘的步骤摘要。

### 目标

- 一个已发布 AgentVersion 可由工作流任务按 Run 固定版本执行。
- 模型输出和每次工具调用受 AgentDef 与 ExecContext 双重上限约束。
- Agent 的能力请求只能调用 AgentDef 白名单中的能力，并经过 Broker 的策略和 Schema 校验。
- 成功、拒绝、超限和中断都能关联 Run、节点、尝试和 TraceID；工作流分支仍只由 DSL 控制。

### 用户故事

- **US-001**：作为流程搭建者，我希望 Agent 节点按发布版本执行，使在途 Run 不被后续改版影响。验收：PG16 集成测试创建两个 AgentVersion，并证明 Run 只加载其固定版本。
- **US-002**：作为租户管理员，我希望 Agent 受预算和能力白名单约束。验收：fake Model 请求耗尽任一上限时停止；未在白名单的工具请求不会进入 Provider。
- **US-003**：作为审计人员，我希望能复盘 Agent 活动。验收：读取 Run 事件能看到步骤序号、模型标识、用量、工具能力引用和结果类别，且不包含凭证。
- **US-004**：作为工作流维护者，我希望无效模型输出走确定性失败出口。验收：Schema 错误最多按定义重试，最终产生标准节点失败并按 DSL `on_failure` 继续。

### 功能需求

- **FR-001**：Agent worker 必须从 Run 固定的 `agent_versions` 解析不可变 AgentVersion。
- **FR-002**：Runtime 必须在调用模型前校验 ExecContext、AgentDef、输入 JSON 和执行截止时间。
- **FR-003**：Runtime 必须限制模型轮数、累计输入/输出令牌、累计费用和工具调用次数。
- **FR-004**：模型请求的每个工具引用必须存在于 AgentDef 白名单中。
- **FR-005**：白名单通过后，工具输入必须经 Capability Broker 调用。
- **FR-006**：Agent 最终输出必须通过发布版本绑定的输出 Schema 校验。
- **FR-007**：输出 Schema 无效时只能按 AgentDef 的有限重试次数重试。
- **FR-008**：每个完成的模型步骤和工具步骤必须产生追加式 `agent.step` 事件。
- **FR-009**：Agent 失败必须作为数据回到工作流执行器，节点跳转按 DSL 已声明的失败出口处理。

### 非目标

本阶段不做多 Agent 委派、并行工具调用、会话/工作区长期记忆、任意模型自选、模型训练、向量数据库、评测平台 UI、开放式自主规划，以及 CRM/合同 Provider。模型供应商的真实凭证和部署级接入作为独立 Provider 装配，不写入 Agent Runtime。

### 设计考量

首条路径采用串行、有界的 ReAct 活动：模型可返回最终 JSON 或一个批次的工具请求；Runtime 逐个检查白名单并调用 Broker，再把工具结果交回模型。步骤计数、工具计数、令牌、费用和总截止时间任一耗尽即失败。

### 技术考量

架构事实来源为 A1 §8.2–8.4、B2 下层契约的 `cp.agent_versions` 和 `agent.step` 事件、C15 §4–5。`internal/agent/runtime` 仅依赖 `execctx`、标准库和 `capability/broker` 接口；平台装配位于 `internal/platform`。不得让 Agent 输出决定 DSL 分支。

### 成功指标

有一条 PG16/JetStream workflow Agent task 集成路径，包含模型步骤、至少一次 Broker 工具调用、Schema 校验、事件复盘和任务重投恢复测试；适用代码门禁全部通过。无性能提升声明。

### 待解问题与已定假设

- 采用串行 ReAct 子集；不支持模型并行工具调用。
- 模型供应商通过内部 Go 接口注入；阶段验收用确定性 fake Provider，不要求在线模型凭证。真实供应商、价格表和区域路由由后续部署配置决定。
- 每次工具调用的幂等键由 Run、节点、固定 AgentVersion、模型步序号和工具序号确定，不使用模型返回的随机调用 ID。输入变化时由 Broker 幂等冲突拒绝。
- Agent 步骤记录只存可复盘的结构化摘要和内容哈希，不把完整提示词、原始文档或模型输出写入 run_events；完整内容外置存储不属于本阶段。

## 二、设计取舍

### Abstract（摘要）

使用单一 Agent Runtime 执行入口、注入式模型接口和现有 Capability Broker。工作流 engine 只调度 Agent task 并保存完成结果；平台层加载固定 AgentVersion、装配 Runtime 和事件写入。模型供应商无法绕过预算、超时和能力边界。

### Design（设计）

1. DSL 编译器将已有 Agent 节点字段保留到解释器 IR，并产生独立的 `invoke_agent` 命令及 `agent` 队列任务。
2. 平台 worker 从 Run 的不可变快照解析 AgentVersion，恢复 Run ExecContext 并派生节点上下文。
3. Runtime 校验定义和输入，依次请求 Model Provider、校验工具白名单、通过 Broker 调用、累积使用量并在满足终止条件时校验最终输出。
4. worker 将输出和有界事件摘要与节点完成 transition 在同一 PostgreSQL 事务中提交。外部模型/能力请求在事务外执行；工具副作用使用稳定幂等键保护重投。
5. 崩溃重投使用相同 Run/节点/版本和调用序号。重复工具调用由 Broker 返回存储结果；模型 query 可再次执行，但不会产生新的工作流分支。

### Rationale（理由与取舍）

- 选择模型接口注入而非在 Runtime 内直接访问某个模型 API：这样核心包不绑定供应商 SDK、凭证或传输协议，测试可确定性复现边界。代价是生产供应商装配不在本阶段出口内。
- 选择串行工具执行而非并发：默认串行与 A1 的安全组合规则一致，也使预算计数、步骤顺序和崩溃恢复易于核验。
- 选择 Broker 作为唯一工具入口，而不是 Runtime 自行实现鉴权和连接器调用：复用阶段 1 已验收的策略、Schema、预算、幂等和审计边界。
- 选择结构化摘要事件而非把完整提示词写入 PostgreSQL：避免把敏感文档复制进工作流事件和哈希链。内容哈希可确认外置材料一致性，但不提供内容重建；该限制在验收报告中明确。

## 三、实现契约

### 摘要

只新增一个 Agent task 执行通道。调度、Runtime、Provider 和事件边界按下面接口协作，外部 API 与数据库表无需新增。

### 架构

全局分层由 `tools/depcheck/depmatrix.yaml` 判定；本需求受 C15 `agent/runtime`、`workflow/interpreter`、`workflow/engine` 与 `platform` 约束。Runtime 不 import workflow engine、DSL、connector 或平台包。

### 数据模型

复用 cp.agent_defs、只追加的 cp.agent_versions、Run 的 agent_versions 快照和 wf.run_events。Run 创建时从固定 FlowVersion 的 Agent 引用生成 agent_versions 快照。新 agent.step 事件版本为 1，沿用下层契约字段 step、model、tokens_in、tokens_out、cost_micro_cny、tool_calls[]、blob_ref，并带工作流节点所需的 node_id、attempt 和结果类别 outcome。运行时将 blob_ref 留空，外置材料存储不在本切片实现范围内；不写入原始提示词、输入正文、输出正文、密钥或模型凭证。

### API 设计

仅定义进程内端口，不新增 HTTP/gRPC API。Runtime 接受完整 ExecContext、不可变 Definition、JSON 输入、Model Provider、Broker 和输出验证器；结果包含 JSON 输出、累计用量和追加式步骤记录。接口与具体字段由 Go 类型表达。

### 业务逻辑

- definition 含版本、模型策略、能力白名单、`max_steps`、`max_tool_calls`、`max_tokens`、`max_cost_cny`、timeout、输出 Schema 引用和有限 Schema 重试数。任何上限缺失或非正值均拒绝。
- 有效截止时间取 Run Deadline、Run 快照 RemainingMS 与 Agent timeout 的最早者。每次 Model/Broker 调用都使用该 deadline。
- 每个模型响应先累计 Provider 报告的用量，再判断费用与令牌上限；Agent 节点人民币上限在 DSL→IR 编译边界向上取整转换为整数 micro-CNY，Runtime 再与 Run ExecContext 快照取较小值。用量格式不合法、费用为负或超限均失败关闭。
- 工具调用必须严格匹配白名单；调用输入交由 Broker 的 manifest Schema 校验。工具执行默认串行。
- 达到 AgentDef `max_steps`、`max_tool_calls`、费用、令牌或 deadline 时返回稳定错误分类。输出 Schema 失败只允许发布定义指定的有限重试。
- Runtime 不读取数据库、系统时钟或网络；时间从 context deadline 和调用方提供的时间来源取得。

### 错误处理

错误分类至少包括 invalid_definition、invalid_input、model_unavailable、budget_exceeded、tool_not_allowed、tool_failed、output_schema_invalid、deadline_exceeded、interrupted。策略拒绝与 Broker 错误保留稳定分类，不暴露底层凭证或原始响应。不可恢复错误由工作流节点失败出口处理。

### 安全

Runtime 每次入口验证完整 ExecContext；工具只能通过 Broker；AgentDef 白名单不可被模型响应改变。Agent 输出是数据，分支仍由 DSL `switch`/`when`/`on_result` 决定。事件只保存有界摘要和哈希；工具和模型事件不写秘密。

### 性能

模型延迟由 Provider 控制；Runtime 的每一步受总 deadline、步数和调用数限制。工具顺序执行。不得在本阶段引入无上限缓冲或并发。

### 测试策略

| 用户故事 | 覆盖用例 |
|---|---|
| US-001 | 固定 AgentVersion 解析与版本隔离集成测试 |
| US-002 | 每类预算边界、工具白名单拒绝、Broker 调用计数测试 |
| US-003 | `agent.step` 字段脱敏、事件顺序和重投集成测试 |
| US-004 | 输出 Schema 成功、有限重试耗尽和 DSL 失败出口测试 |

### 实施计划

1. 扩展 DSL 编译和解释器 Agent 命令，确保 Agent 仍是外部 activity。
2. 完成 `internal/agent/runtime` 的有界串行循环、Provider/Validator 端口和测试。
3. 接入固定 AgentVersion 解析、Agent task worker、Broker 和事件事务提交。
4. 运行结构、依赖、租户隔离、lint、race test、build、vet 与 PG16/JetStream 集成验收。

### 开放问题与风险

确定性 fake Provider 不能证明任何真实模型的准确率、费用或区域驻留；完整提示词不入事件意味着仅凭数据库事件不能还原原始模型请求。真实模型接入、DLP、审批策略和完整 Agent 评测仍在后续阶段。
