# 生产 Capability Broker 装配

状态：已决定但未完成

## 术语表

| 中文 | 英文缩写 | 英文全称或说明 |
| --- | --- | --- |
| 能力调用入口 | Capability Broker | 工作流与 Agent 调用能力的唯一入口 |
| 执行上下文 | ExecContext | 固定租户、Run、主体、策略版本与预算的上下文 |
| 运行实例 | Run | 一次绑定不可变工作流版本的执行 |
| 行级安全 | RLS, Row-Level Security | 数据库按租户限制行读写 |
| 访问控制列表 | ACL, Access Control List | 本规格中指 Agent 声明的能力白名单 |
| PostgreSQL 集成测试 | PG16 | PostgreSQL 16 集成测试环境 |
| 可靠消息流 | JetStream | NATS JetStream 消息持久化机制 |
| 架构决策记录 | ADR, Architecture Decision Record | 记录架构取舍及理由的项目文档 |
| 验收契约 | Acceptance Contract | 可执行验证方式与人工验收步骤 |
| 单次开发状态 | dev state | `.dev/run.json` 中本轮流程判据与进度 |

## 一、产品需求

### 概述

当前工作流已经有 Capability Broker 调用接口，也已有 PostgreSQL Catalog、策略、预算、限流和幂等适配器，但生产 workflow-engine 尚未把这些端口装配成一个真实调用链，审计落库也缺少 Broker 适配器。本功能把这些组成件接入生产运行时，并在缺少关键依赖时拒绝调用。

### 目标

- workflow-engine 启动时装配非空的生产 Broker，供 PostgreSQL 与 Temporal worker 共用。
- 一个工作流能力任务走过 Catalog、固定策略、预算、限流、Schema、Provider、幂等账本和持久审计。
- 重复命令不会因任务重试而重复执行；恢复始终保留原幂等键。
- 所有租户业务写入受显式 tenant 条件和 RLS 约束。
- 没有 Provider 或审计存储不可用时，系统 fail closed。

### 用户故事

- **US-001**：作为平台运维人员，我希望 workflow-engine 生产启动自动接入 Broker，使真实任务不依赖测试 fallback。验收：Bald 进程集成测试启动时检查 Broker 注入；设置 `WORKFLOW_ENGINE_ACCEPTANCE_BROKER=unavailable` 不改变生产装配。
- **US-002**：作为租户管理员，我希望工作流能力调用受 Run 固定策略、预算和限流约束。验收：PG16 集成测试触发 workflow task，检查超预算、策略拒绝和限流拒绝都不会调用 Provider。
- **US-003**：作为审计人员，我希望调用成功与拒绝都能追溯且能检测链断裂。验收：PG16 测试检查租户内审计序号、前驱哈希和事件哈希，并验证租户隔离。
- **US-004**：作为业务负责人，我希望命令重试复用已成功结果，避免重复业务动作。验收：并发重复投递同一 idempotency key 时 Provider 调用一次，重建 Broker 后返回 ledger 中校验过的结果。

### 功能需求

- **FR-001**：workflow runtime 在建立 PostgreSQL pool 后构造生产 Broker。
- **FR-002**：PostgreSQL 与 Temporal worker 共用同一 Broker 实例。
- **FR-003**：Provider 解析必须精确匹配 manifest 的 provider type 与 ref。
- **FR-004**：Provider 未注册时 Broker 必须拒绝调用并写拒绝审计。
- **FR-005**：生产装配不得读取 acceptance-only Broker 环境变量。
- **FR-006**：调用审计必须写入现有 `aud.audit_events` 租户哈希链。
- **FR-007**：命令成功结果必须在成功审计前按 fencing token 持久化。
- **FR-008**：审计写入失败必须回滚该审计事务，并按命令副作用返回 fail-closed 错误。
- **FR-009**：业务数据存取必须从 ExecContext 取得租户与 Run 身份，并逐租户过滤、受 RLS 保护。
- **FR-010**：同 key 的输入、principal 或固定 policy version 不一致时必须返回冲突。
- **FR-011**：补偿映射值按 RFC 6901 JSON Pointer 从原 Provider 结果读取，非法或缺失路径拒绝补偿。

### 非目标

- 不交付真实 CRM、文档解析或知识库连接器。
- 不实现 Agent Runtime、设计器、用户代码沙箱或出站网络控制。
- 不宣称本地集成测试证明了 K8s、灾备、外部安全评估或合规认证。

### 设计考量

本阶段应验证 Broker 的基础设施调用链，不绑定到合同业务系统。Provider 通过显式接口和注册表注入，具体外部实现由合同审查场景阶段完成。审计记录保存调用主体、节点和固定策略版本，不保存原始输入、输出、凭证或原始幂等键。

### 技术考量

服务分层和允许依赖以 `tools/depcheck/depmatrix.yaml` 及 C15 为准。本次不新增业务域；平台适配器和 Bald 组件组装依赖业务接口。`aud.audit_events` 与 `aud.chain_heads` 已由基础迁移创建，新增迁移补齐其租户 RLS 策略。

### 成功指标

PCB1 至 PCB9 全部通过；所有拒绝与成功测试都能解释 Provider 是否被调用及其持久记录；未实现的外部 Provider 范围在阶段报告中明确标记。

### 待解问题与假设

- 本地环境具备 PG16 与 JetStream 容器测试依赖；若不可用，具体门禁标为未运行。
- Provider 注册表由平台装配层显式提供。当前空注册表允许进程启动，但任何未注册能力都拒绝执行。
- 审计记录的 idempotency key 采用 SHA-256 摘要，避免把原始调用键暴露到审计表。

## 二、设计取舍

### 摘要

在平台层提供生产 Broker 工厂、精确 Provider 注册解析器和 PostgreSQL 哈希链 Auditor；在 workflow runtime 生命周期内创建并注入同一个 Broker。已有 Broker 服务继续负责调用顺序和稳定错误语义。

### 设计

1. Runtime 从现有数据库连接构造 Catalog、Policy Authorizer、Budget Ledger、Limiter、Invocation Ledger 和 Auditor。
2. Provider registry 使用不可变 `(type, ref) → broker.Provider` 映射。没有映射时返回可识别的解析失败，不进行隐式网络调用。
3. 审计事务从 ExecContext 读取身份，校验 tenant UUID、设置事务 tenant，锁定 `aud.chain_heads`，生成事件哈希、插入事件并更新链头。
4. Broker 命令调用先获取 ledger claim，再调用 Provider，按 fence 保存成功结果，最后写审计。未知结果保留原 key 及 ledger 状态。
5. acceptance-only fallback 从 workflow-engine 生产装配中移除；测试通过显式注入 fake provider 和端口完成。

### 理由与取舍

选择在 `internal/platform` 组装适配器，符合 C15 对平台装配层的定位，并避免业务域互相 import。选择显式 Provider 注册，避免根据 manifest 字符串隐式连接外部系统或让缺少配置时调用退化为成功。

放弃在本阶段直接实现通用 HTTP Connector：仓库没有已决定的凭证投影、出站代理和连接器协议闭环；若现在直接访问 CRM，会把安全边界和外部 API 假设混入 Broker 收尾。实际连接器跟随场景 A 的具体契约实现。

放弃在应用日志中记录审计：应用日志没有现有审计表的租户哈希链、稳定引用和数据库事务语义，不能满足成功/拒绝记录的可验证要求。

## 三、实现契约

### 摘要

改动集中在 `internal/platform`、`internal/bootstrap`、`internal/capability/broker`、迁移、规格和集成测试；不新增模块间依赖方向。

### 架构

沿用 `tools/depcheck/depmatrix.yaml` 原生依赖门禁，并遵守 `docs/c15-repo-guardrails.md` §2、§4、§5.3。平台可依赖 Broker；Broker 不依赖平台。Bald Provider 装配只位于 `internal/bootstrap` 生成器维护范围及 `internal/platform` 允许边界内。

### 数据模型

复用 `aud.audit_events` 与 `aud.chain_heads`。审计 payload 只包含 `capability`、`outcome`、`error_code`、`idempotency_key_hash`、`node_id`、`attempt`、`principal_id`、`principal_kind` 和 `policy_version`。事件类型固定为 `capability.invocation`，schema version 为 1。新迁移在两个表上启用 RLS，并限定策略为当前 `lantai.tenant_id`。所有 SELECT/INSERT/UPDATE 均显式带 tenant id；哈希链写入在一个事务内完成。

哈希沿用 C10 的 `SHA256(prev_hash || canonical_json({type, payload, seq, occurred_at}))`。本事件只由固定结构体字段和规范 UTC 时间构造，payload 使用 JSON 对象；数据库读回时按规范 JSON 字节重算。

补偿输入映射在平台层以 RFC 6901 JSON Pointer 实现。`input_map` 的键是补偿输入字段，值为 Provider 原成功结果中的 JSON Pointer。仅支持 JSON object/array 路径读取，不支持表达式或 IO；目标输入 Schema 由 Broker 校验。

### API 与错误

不增加外部 HTTP/gRPC API。Broker 的现有 `Invoke` 和 `Compensate` 接口不变。Provider 解析失败使用现有 Broker 错误包装路径；审计写失败保留 `audit_write_failed`，命令副作用返回 `outcome_unknown`。

### 业务逻辑

- query provider 错误允许按 Broker 既有分类重试。
- command 使用 manifest 声明的 key，ledger 唯一键按 `(tenant, run, capability, key)` 作用域。
- 命令成功结果只有在 fence 仍有效时才能从 `in_flight` 转为 `succeeded`。
- 同 key 的 principal、policy version 或输入摘要不匹配时拒绝，不覆盖已有记录。
- 已成功调用的重试先重新授权及执行预算/限流规则，再读取并校验 ledger 结果、补写成功审计。
- Provider 注册键必须与 manifest type/ref 精确匹配；解析失败不得调用任何 Provider。

### 安全

ExecContext 是租户、Run、主体和固定策略版本的唯一来源。所有业务 SQL 带 tenant 条件并通过 RLS。审计不记录原始输入、输出、secret 或 idempotency key。外部 Provider 不属于本阶段实现。

### 性能

本阶段不承诺吞吐数字。审计链按租户锁头行串行写入，是既定不可抵赖性成本；集成测试需验证事务正确性，不用单机结果推断生产容量。

### 测试策略

| 用户故事 | 测试 |
| --- | --- |
| US-001 | Bald runtime process integration |
| US-002 | Broker platform integration: policy/budget/limiter deny paths |
| US-003 | Auditor PostgreSQL chain, rollback, and RLS integration |
| US-004 | Invocation Ledger PostgreSQL concurrency, retry, restart, fencing integration |
| US-005 | JSON Pointer compensation mapper unit tests; target manifest Schema validation through Broker |

功能需求由各验收标准映射：FR-001—FR-005 对应 PCB1/PCB2；FR-006—FR-008 对应 PCB7；FR-009 对应 PCB9；FR-010 对应 PCB5；FR-011 对应 PCB8。完整工作流调用由 PCB3/PCB4 覆盖。

### 实施计划

1. 实现 PostgreSQL Auditor、RLS 迁移及哈希链测试。
2. 实现 Provider registry 和完整生产 Broker 工厂。
3. 将工厂接入 workflow-runtime 生命周期，删除 acceptance-only 生产回退。
4. 增加真实 Workflow task 集成测试并修正故障恢复行为。
5. 更新验收状态、变更记录和开发报告，运行结构、依赖、隔离、能力、Go 与容器门禁。

### 开放问题与风险

- 真实 CRM/文档 Provider 需单独定义凭证投影、网络访问和外部响应错误映射，不能由本阶段的测试 Provider 代表。
- C10 对审计哈希的 RFC 8785 规范化细节若与现有历史写入实现不一致，必须保持既有事件可读并为新事件使用明确 schema version；不得重写历史审计。
- 容器可用性和数据库角色权限会影响集成门禁；环境未满足时记录未验证，不降低测试断言。
