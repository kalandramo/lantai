# Lantai 工程契约索引

本目录保存项目长期契约。它不替代代码、迁移、协议生成物或 `docs/` 中已经存在的架构和变更文档。

## 事实来源

| 内容 | 事实来源 | 归属规则 |
| --- | --- | --- |
| 项目边界与硬规则 | [`AGENTS.md`](../AGENTS.md)、[`docs/c15-repo-guardrails.md`](../docs/c15-repo-guardrails.md) | 规则只能在 AGENTS 或护栏文档中定义 |
| 架构与服务映射 | [`docs/a1-architecture.md`](../docs/a1-architecture.md)、[`docs/b2-upper-contracts.md`](../docs/b2-upper-contracts.md)、[`docs/b2-lower-contracts.md`](../docs/b2-lower-contracts.md) | 规格引用这些文档，不复制其全文 |
| 变更与决策 | [`docs/changes/`](../docs/changes/)、[`docs/decisions-log.md`](../docs/decisions-log.md) | 现有历史记录继续作为兼容事实来源 |
| Go 依赖与质量门禁 | [`go.mod`](../go.mod)、[`Makefile`](../Makefile)、[`.github/workflows/`](../.github/workflows/) | 命令必须能直接执行，CI 不另造一套规则 |
| 服务装配与配置 | [`appspec.json`](../appspec.json)、[`configs/`](../configs/)、[`deploy/`](../deploy/) | AppSpec/Bald 生成物是启动事实来源 |
| 数据库与协议 | [`migrations/`](../migrations/)、[`sqlc.yaml`](../sqlc.yaml)、[`buf.yaml`](../buf.yaml)、[`buf.gen.yaml`](../buf.gen.yaml)、[`proto/`](../proto/) | 迁移和生成配置优先于手写说明 |

## 规格目录

- [`idea/`](idea/)：想法、RFC 和 PRD，不承诺实现。
- [`spec/`](spec/)：已经决定实现的功能规格。
- [`acceptance/`](acceptance/)：可执行的验收契约。
- [`adr/`](adr/)：架构取舍；已有 ADR 等价物先链接到 `docs/changes/`。
- [`logs/`](logs/)：需要长期保留的工作记录。

当前新增决策：[`workflow-backend-receipt-atomicity.md`](adr/workflow-backend-receipt-atomicity.md)。工程契约目录由 [`P0-CR-33-project-contract-layout.md`](../docs/changes/P0-CR-33-project-contract-layout.md) 登记。

项目目标与阶段顺序：[Lantai 项目阶段路线图](spec/project-roadmap.md)；对应[阶段路线验收](acceptance/project-roadmap.md)。阶段 1、2 已通过阶段性用户验收；阶段 3 后端切片自动验收已通过，待用户阶段性验收：[场景 A 合同审查后端闭环设计](spec/场景A合同审查后端闭环-设计.md)及[验收契约](acceptance/场景A合同审查后端闭环-验收.md)。

已实现并验证：[生产 Capability Broker 装配规格](spec/生产CapabilityBroker装配-设计.md) 与[验收契约](acceptance/生产CapabilityBroker装配-验收.md)，对应阶段 1 的本地 PG16、JetStream、Temporal mixed runtime 与 Bald 进程验收。真实第三方 Provider/连接器尚未实现。

已实现并验证：[有界 Agent 运行时设计](spec/有界Agent运行时-设计.md) 与[验收契约](acceptance/有界Agent运行时-验收.md)。Run 固定 AgentVersion、预算受限 Runtime、Agent task worker、Broker 工具端口和追加式 `agent.step` 均通过代码门禁与 PG16/JetStream 集成；真实模型供应商与场景 A 外部 Provider 仍未验证。

已实现并验证：[P1-CR-39：Capability 补偿输入映射](../docs/changes/P1-CR-39-compensation-input-map.md)。平台 JSON Pointer mapper 已实现并通过单测和生产 Broker 集成调用；已发布 manifest v2 保持不变，业务 Provider 新版本及真实补偿仍待场景 A 阶段。

已实现并验证：[P1-CR-40：合同状态更新 v3 补偿输出](../docs/changes/P1-CR-40-contract-update-compensation-output.md)与[P1-CR-41：Saga 补偿审批证据](../docs/changes/P1-CR-41-compensation-approval-evidence.md)完成生产 Broker 授权与幂等补偿集成验证；场景 A 确定性解析/Agent/人工审批/状态更新路径也已通过容器集成，真实 Provider 与外部交付仍待验证。

已实现并验证：[插件扫描与沙箱准入规格](spec/插件扫描与沙箱准入-设计.md)与[验收契约](acceptance/插件扫描与沙箱准入-验收.md)。当前租户/工作区的已扫描活动安装才能创建沙箱；Deno Host、gVisor 本地运行时和出站代理路径有自动化证据。恶意插件红队与扫描器信任根仍未验证。

已实现并验证：[P1-CR-34：Broker 预算扣减与幂等恢复契约](../docs/changes/P1-CR-34-broker-budget-idempotency.md)。持久预算、幂等账本和生产 Broker 调用链均通过本地集成验收。

已实现并验证：[Capability 策略契约（C13 v1）](spec/capability-policy.md) 与 [验收契约](acceptance/capability-policy.md)。P1-CR-35 已批准，PostgreSQL Authorizer 和生产 Broker 策略调用链通过本地验收。

已实现并验证：[P1-CR-36：Capability Catalog 内置能力的租户范围](../docs/changes/P1-CR-36-capability-catalog-tenant-scope.md)。全局 cp.capabilities 精确只读查询已列入单查询 tenantcheck 白名单；租户私有能力仍受 tenant_id 与 RLS 限制。

已实现并验证：[P1-CR-37：Capability 分布式限流语义](../docs/changes/P1-CR-37-capability-rate-limiter.md)。PostgreSQL Limiter adapter 与 production Broker 调用链通过 PG16 集成验收。

## 状态词

- **已实现并验证**：有代码和可复现的测试或人工步骤证据。
- **已决定但未完成**：方向已批准，但验收证据或实现仍缺。
- **计划中**：只有计划或需求记录，没有实现承诺。
- **未验证**：代码可能存在，但当前没有足够证据证明目标环境成立。

## 同步规则

代码仓与公共文档仓分离。代码仓 github.com/kalandramo/lantai 是工程事实来源，公共网站仓
 github.com/kalandramo/lantai-docs 是发布载体。文档仓通过定时任务、手动触发和可选的
repository_dispatch 自动检出代码仓的精确提交，并把 README.md、CHANGELOG.md（存在时）和
docs/**/*.md 同步到文档仓的 assets/source/；data/source-manifest.json 记录提交和 SHA-256 校验值。
文档页面的双语整理仍需人工维护，且不能把缺失的文件、未验证的能力或架构计划写成已实现。

代码行为、迁移、协议和装配文件是各自领域的源；规格与验收文档必须在同一变更中更新。dev 目录
是单次运行状态，已由根 gitignore 忽略。
