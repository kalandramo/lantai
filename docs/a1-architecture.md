# 企业智能体平台架构设计文档

版本：v1.0 草案　｜　定位：开箱即用的企业智能体平台　｜　内核语言：Go

## 1. 摘要

**产品名称**：lantai（兰台），与仓库名和 Go module 路径 `github.com/kalandramo/lantai` 一致。
**产品定位**：一个开箱即用的企业智能体平台。业务人员用可视化方式编排**确定性工作流**，在需要理解、判断、生成的环节嵌入**受约束的 Agent 节点**；开发者可以上传任意代码（TypeScript 优先）扩展节点、连接器和渠道，代码在强隔离沙箱中运行。

**四项已确认的产品决策**，它们决定了整篇架构：

| 决策 | 架构后果 |
|---|---|
| 开箱即用 | 必须有可视化设计器、预置连接器库、模板市场、一键部署，而不只是 SDK |
| 用户可上传任意代码 | 沙箱、供应链安全、资源配额、出站网络控制是一等需求，不是后期补丁 |
| 确定性工作流为主 | 业务控制流由 DSL 解释器执行，状态可持久化、可恢复、可重放；LLM 不决定流程走向 |
| Agent 节点为辅 | Agent 是工作流中的一种有预算、有 Schema、有能力白名单的受限活动 |

**核心架构结论**：

1. **Go 做平台内核**：身份、策略、工作流引擎、事件日志、调度、网关、沙箱编排、审计。变化慢、必须稳定。
2. **TypeScript 做官方一等扩展语言**：连接器、渠道适配器、代码节点、自定义工具。变化快、外部 SDK 多。
3. **不追求 Go 代码热卸载，追求"能力热切换"**：新旧版本并行，路由切换，旧实例排空后销毁。
4. **工作流控制流由 DSL 与确定性解释器定义，不暴露"用代码写工作流"的能力**：执行后端通过 Workflow Port 隔离。P0 起始实现为 PostgreSQL；G2 负载未达目标后按 D4 裁决改用 Temporal，保持 DSL 与解释器语义不变。
5. **dsh 的思想用在两处**：Agent 节点内部的运行时（事件日志为唯一真相、可逆效应、工具三道关、拒绝优先），以及插件生命周期（所有注册必须可撤销）。但不把 dsh 的"无特权内核、主循环可热插拔"扩展成全平台抽象，因为企业平台需要的是可治理而不是最大灵活。
6. **所有执行范式统一成 Run**：IM 消息、定时器、业务事件、API 调用都是 Trigger，启动一个 Run；对话型智能体是"每条消息一个短 Run 加会话记忆"。

**关键假设**（未经你确认，文档按此展开，第 21 节列出需要你校正的项）：同时支持 SaaS 多租户和客户私有化部署；首批渠道只做飞书，钉钉、企业微信进需求池（不排期），Slack 和 Teams 更后；首批业务连接器为 HTTP/OpenAPI、数据库、邮件、文件和一个 CRM；团队 8 到 12 名工程师。

---

## 2. 目标与非目标

### 2.1 目标

| 编号 | 目标 | 验收方式 |
|---|---|---|
| G1 | 业务人员无需写代码即可搭建"触发、处理、审批、执行、通知"的流程 | 内部非研发人员 1 小时内搭出一个可运行流程 |
| G2 | 流程可靠：崩溃、重启、升级后不丢、不重复执行有副作用的步骤 | 混沌测试下 Run 最终状态正确率 100% |
| G3 | Agent 节点可控：有预算、有输出 Schema、有人工兜底、可复盘 | 每个 Agent 节点执行可从日志完整重建 |
| G4 | 用户代码安全：租户 A 的代码无法读到租户 B 的数据，无法访问内网 | 通过逃逸与越权红队测试 |
| G5 | 渠道接入统一：同一个流程可由飞书、API 触发（钉钉、企微进需求池） | 新增一个渠道适配器不改动流程与 Agent |
| G6 | 全链路可审计：谁触发、谁批准、模型看了什么、系统改了什么 | 审计包可导出并通过合规评审 |
| G7 | 开箱即用：K8s 一键部署，单机开发模式 5 分钟可跑 | 只用 PostgreSQL 16+，开发环境用容器起 PG |

### 2.2 非目标（第一阶段明确不做）

- 不做通用"代码即工作流"引擎（那是 Temporal 的赛道）。
- 不做完全自主、无预算上限的多智能体集群。
- 不做 Coding Agent 专用能力（IDE 集成、仓库级长任务），它们可作为后期模板。
- 不自研大模型，不做模型训练与微调平台。
- 不做通用 iPaaS 全量连接器库，先做高频的 20 个。

---

## 3. 关键决策记录

| 编号 | 决策 | 原因 | 代价与取舍 |
|---|---|---|---|
| D1 | Go 内核 | 高并发、部署简单（静态二进制）、运维友好、企业与云原生生态成熟 | 插件动态性不如 TS，靠协议与多语言宿主弥补 |
| D2 | 插件通过进程外协议接入，不用 Go `plugin` 包 | Go 代码无法安全卸载，且受构建链与平台限制 | 调用有 RPC 开销（本机 unix socket，通常是亚毫秒到毫秒级，需实测） |
| D3 | 工作流用 DSL 加解释器 | 确定性、可视化、可静态分析（权限、成本、风险）、可版本固化 | 表达力受限，复杂逻辑需写代码节点 |
| D4 | 工作流执行后端采用 Temporal；PostgreSQL 保留控制面、定义和查询投影 | P0 PG 原型未达到 3,000 tasks/s 与 200ms 调度 P95 门槛，按 G2 后备路线切换 | 私有化需额外部署 Temporal 集群与持久存储，并治理投影的一致性 |
| D5 | Workflow Port 是 API、Channel、Agent 到执行后端的强制边界；Temporal 为首个生产 adapter | 替换后端不改变 DSL、Interpreter 和设计器契约 | 多一层接口与 adapter 运维 |
| D6 | Agent 节点只能被声明为"有界活动" | 防止预算失控、无限递归、权限扩大 | 不支持开放式自主任务，需另建"自主模式"并默认关闭 |
| D7 | 用户代码默认在 gVisor 或 microVM 中运行，租户为隔离边界 | 任意代码必须假设为恶意 | 冷启动与资源成本上升，需预热池 |
| D8 | 能力（Capability）作为统一目录，Tool、Command、Query、Event 是其子类型 | 工作流节点与 Agent 共用同一套能力、权限与审计 | 目录与契约治理工作量 |
| D9 | 渠道网关独立于 Agent | IM 的去重、重试、限流、卡片回调与 Agent 逻辑无关 | 多一个服务 |
| D10 | 四类日志分层 | 交互、Agent、工作流、审计的语义和保留期不同 | 需要统一的事件基础设施 |

---

## 4. 用户角色与典型场景

### 4.1 角色

| 角色 | 诉求 | 主要使用的产品面 |
|---|---|---|
| 业务搭建者 | 不写代码搭流程、配 Agent | 可视化设计器、模板市场 |
| 业务用户 | 在 IM 里提需求、做审批 | 飞书、Web（钉钉、企微进需求池） |
| 开发者 | 写连接器、代码节点、自定义渠道 | CLI、SDK、本地调试器 |
| 租户管理员 | 管成员、权限、密钥、预算 | 管理控制台 |
| 安全与合规 | 审批策略、审计、数据分级 | 策略中心、审计中心 |
| 平台运维 | 部署、扩容、升级、告警 | Helm、仪表盘 |

### 4.2 三个标杆场景

**场景 A：合同审查流程（Workflow 为主，Agent 为辅）**

```text
飞书群内 @机器人 并上传合同
  → 文件解析（确定性节点）
  → Agent 节点：抽取条款并标注风险，输出结构化 JSON
  → 条件分支：风险等级 ≥ 高
      → 法务审批（人工任务，24 小时超时升级）
  → 写入合同系统（Command，幂等）
  → 飞书卡片回复结果
```

**场景 B：销售商机跟进（事件触发，无会话）**

```text
CRM 事件：商机金额 > 100 万且 7 天无更新
  → 查询客户近期工单与邮件（Query）
  → Agent 节点：生成跟进建议
  → 发送给销售负责人，等待 3 天
  → 无响应则升级给销售主管
```

**场景 C：员工 IT 助手（对话型）**

```text
飞书私聊 → 意图路由（规则优先，模型兜底）
  → 子流程：重置密码 / 申请权限 / 查工单
  → 无法识别时进入"通用问答 Agent"（只读能力）
```

这三个场景覆盖了：IM 触发、业务事件触发、长时间等待、人工任务、结构化 Agent 输出、副作用幂等、对话型入口。后续所有设计以它们作为验收用例。

---

## 5. 总体架构

### 5.1 分层视图

```text
┌────────────────────────────────────────────────────────────────┐
│ 体验层  可视化设计器 / 管理控制台 / 审批中心 / 模板市场 / CLI    │
└───────────────────────────────┬────────────────────────────────┘
┌───────────────────────────────▼────────────────────────────────┐
│ 接入层  API Gateway / Channel Gateway(飞书；其它渠道进需求池)  │
│         Webhook 入口 / 事件总线适配(Kafka·MQ) / 定时器          │
└───────────────────────────────┬────────────────────────────────┘
┌───────────────────────────────▼────────────────────────────────┐
│ 控制面  租户·身份·RBAC·策略·密钥·插件仓库·应用与流程版本·预算   │
└───────────────────────────────┬────────────────────────────────┘
┌───────────────────────────────▼────────────────────────────────┐
│ 编排面  Workflow Engine（确定性）                               │
│         Trigger Router / Scheduler / Human Task / Saga          │
└───────────────┬──────────────────────────────┬─────────────────┘
┌───────────────▼───────────────┐ ┌────────────▼─────────────────┐
│ Agent Runtime（有界活动）      │ │ Capability Broker             │
│ 上下文·模型路由·工具管线·日志  │ │ 目录·鉴权·幂等·限流·审计      │
└───────────────┬───────────────┘ └────────────┬─────────────────┘
┌───────────────▼──────────────────────────────▼─────────────────┐
│ 执行面  Plugin Hosts：TS Worker / WASM / 容器 / 远程服务        │
│         Sandbox Manager（gVisor·microVM）/ Egress Proxy         │
└────────────────────────────────────────────────────────────────┘
        数据底座：PostgreSQL / 对象存储 / Redis / NATS / Vault·KMS
```

### 5.2 核心服务清单

| 服务 | 职责 | 语言 | 是否可水平扩展 |
|---|---|---|---|
| api-gateway | 认证、限流、路由、REST 与 Connect RPC | Go | 是 |
| channel-gateway | IM 渠道收发、验签、去重、格式转换 | Go（内核）+ TS（适配器） | 是 |
| control-plane | 租户、用户、策略、应用、插件仓库、预算 | Go | 是 |
| workflow-engine | 解释执行工作流、调度、定时器、人工任务 | Go | 是（分片 + 租约） |
| agent-runtime | 执行 Agent 节点，模型调用与工具管线 | Go | 是 |
| capability-broker | 能力目录、调用鉴权、幂等、审计 | Go | 是 |
| plugin-host-manager | 管理 TS Worker、WASM 实例、容器、健康与路由 | Go | 是 |
| sandbox-manager | 沙箱池、预热、配额、回收 | Go | 是 |
| egress-proxy | 沙箱出站流量代理，域名白名单、审计、DLP | Go | 是 |
| build-service | 用户代码构建、依赖解析、扫描、签名 | Go + 沙箱 | 是 |
| audit-service | 审计事件接收、防篡改链、导出 | Go | 是 |
| web-console | 设计器与控制台 | TypeScript/React | 是 |

开发模式下，前七个服务可合并为单进程（`harness serve --all`），降低上手门槛；生产模式按服务拆分部署。

### 5.3 统一执行上下文

所有跨服务、跨语言的调用必须携带同一份上下文，缺任何一项即拒绝：

```go
type ExecContext struct {
    TenantID    string
    WorkspaceID string
    Principal   Principal      // 发起者：用户、服务账号、触发器
    RunID       string
    NodeID      string
    Attempt     int
    TraceID     string
    Budget      BudgetLease    // 剩余 token、费用、时间、调用次数
    PolicyVer   string         // 本次执行绑定的策略版本
    DataClass   DataClass      // 当前上下文的数据最高密级
    Deadline    time.Time
}
```

这是防止权限扩大、成本失控、审计断链的基础。

---

## 6. 领域模型

### 6.1 核心实体

| 实体 | 含义 | 说明 |
|---|---|---|
| Tenant | 租户 | 隔离的最高边界 |
| Workspace | 工作空间 | 租户内的部门或项目，权限与资源配额单位 |
| App | 应用 | 一组流程、Agent、触发器、配置的发布单元 |
| Flow | 流程定义 | DSL 文档，不可变版本（FlowVersion） |
| Trigger | 触发器 | 渠道消息、Webhook、定时、业务事件、手动、子流程调用 |
| Run | 一次执行 | 由 Trigger 创建，绑定具体 FlowVersion，是平台统一的执行单位 |
| NodeExecution | 节点执行 | 一次 Run 中某节点的一次尝试 |
| Session | 会话 | 对话型应用的上下文容器，一个 Session 可产生多个 Run，Run 可以没有 Session |
| AgentDef | Agent 定义 | 目标、提示词、模型策略、能力白名单、预算、输出 Schema |
| Capability | 能力 | 平台统一的可调用单元，见第 9 节 |
| Connector | 连接器 | 一组能力加凭证与事件订阅的打包 |
| Plugin | 插件 | 用户或官方代码包，向平台提供能力、节点、渠道适配器 |
| HumanTask | 人工任务 | 审批、填写、确认，带超时与升级 |
| Secret | 密钥引用 | 平台只存引用，明文在 Vault/KMS |

### 6.2 关系

```text
Tenant ─┬─ Workspace ─┬─ App ─┬─ Flow ── FlowVersion(不可变)
        │             │       ├─ AgentDef ── AgentVersion
        │             │       └─ Trigger
        │             └─ Connector / Plugin 安装实例 / Secret 引用
        └─ Policy / Budget / Member

Trigger ──创建──► Run ─┬─ NodeExecution*
                       ├─ HumanTask*
                       ├─ Timer* / Signal*
                       └─(可选) Session
```

**关键约束**：Run 在创建时固化 FlowVersion、AgentVersion、PolicyVer。流程更新不影响运行中的 Run，除非显式迁移。

---

## 7. 工作流引擎（平台的心脏）

### 7.1 设计原则

1. **控制流只由解释器决定**。模型输出只能作为数据进入条件表达式，不能直接决定"下一个节点是什么"。
2. **每次状态迁移先落库再执行副作用**，并通过 outbox 保证至少一次投递，配合幂等键达到"效果恰好一次"。
3. **节点是活动（Activity）**：可重试、可超时、可补偿、可取消。
4. **流程版本不可变**，Run 固化版本。
5. **所有等待都持久化**：定时器、人工任务、外部回调、信号都是数据库中的记录，进程内不保存等待状态。

### 7.2 DSL 示例

DSL 使用 YAML（设计器内部存储为 JSON，二者等价）。表达式使用 CEL。

```yaml
apiVersion: flow/v1
kind: Flow
metadata:
  name: contract-review
  version: 12
triggers:
  - id: feishu_upload
    type: channel.message
    channel: feishu
    when: "trigger.message.has_file == true && trigger.message.mentions_bot == true"
inputs:
  file: "${trigger.message.files[0]}"
nodes:
  - id: parse
    type: capability
    capability: doc.parse@1
    input: { file: "${inputs.file}" }
    retry: { max: 3, backoff: exponential, initial: 2s }
    timeout: 60s
    next: review

  - id: review
    type: agent
    agent: contract-reviewer@5
    input: { text: "${nodes.parse.output.text}" }
    budget: { max_steps: 6, max_tokens: 40000, max_cost_cny: 3.0, timeout: 180s }
    output_schema: schemas/contract_risk.json
    on_failure: { goto: manual_review }
    next: route

  - id: route
    type: switch
    cases:
      - when: "nodes.review.output.risk_level in ['high','critical']"
        goto: legal_approval
      - when: "nodes.review.output.confidence < 0.7"
        goto: manual_review
    default: write_back

  - id: legal_approval
    type: human_task
    assignee: { role: legal_reviewer }
    form: forms/legal_decision.json
    sla: { due: 24h, escalate_to: { role: legal_manager } }
    on_timeout: { action: escalate }
    on_result:
      - when: "result.decision == 'approve'"
        goto: write_back
      - when: "result.decision == 'reject'"
        goto: notify

  - id: manual_review
    type: human_task
    assignee: { role: legal_reviewer }
    form: forms/manual_review.json
    next: write_back

  - id: write_back
    type: capability
    capability: contract.update_status@3
    side_effect: command
    idempotency_key: "${run.id}:${node.id}"
    input:
      contract_id: "${inputs.file.contract_id}"
      status: "reviewed"
      risk: "${nodes.review.output.risk_level}"
    compensate:
      capability: contract.revert_status@2
    next: notify

  - id: notify
    type: channel.reply
    channel: "${trigger.channel}"
    template: templates/review_result_card
    next: end

  - id: end
    type: end
```

### 7.3 节点类型

| 类型 | 说明 | 是否有副作用 |
|---|---|---|
| capability | 调用能力目录中的 Query 或 Command | Query 无，Command 有 |
| code | 运行用户上传的代码（沙箱） | 取决于声明 |
| agent | 受约束的 Agent 活动 | 取决于其能力白名单 |
| switch / if | 条件分支 | 否 |
| parallel / map | 并行分支、对集合逐项执行 | 否 |
| wait | 等待时间、外部信号或事件 | 否 |
| human_task | 人工审批、填表、确认 | 否 |
| channel.send / reply | 向渠道发送消息或卡片 | 是 |
| subflow | 调用子流程 | 取决于子流程 |
| transform | CEL 或 WASM 数据转换 | 否 |
| loop | 有上限的循环（必须声明 max_iterations） | 否 |
| end / fail | 终止 | 否 |

**循环必须有上限，递归调用子流程必须有深度上限**，设计器在发布时静态校验。

### 7.4 Run 与节点状态机

```text
Run:   Pending → Running ⇄ Waiting → Succeeded
                    │         │
                    ├→ Failed ├→ TimedOut
                    ├→ Cancelling → Cancelled
                    └→ Compensating → Compensated / CompensationFailed

Node:  Scheduled → Running → Succeeded
                       │
                       ├→ Retrying（回到 Scheduled，attempt+1）
                       ├→ Failed
                       ├→ Skipped（分支未选中）
                       └→ Compensated
```

`CompensationFailed` 是高危状态，必须告警并转人工处理。

### 7.5 持久化与调度（Go + PostgreSQL）

**核心表**：

```sql
CREATE TABLE runs (
  tenant_id     uuid NOT NULL,
  run_id        uuid PRIMARY KEY,
  flow_version  bigint NOT NULL,
  state         text NOT NULL,
  context       jsonb NOT NULL,        -- 节点输出索引，大对象存 URI
  trigger_id    text,
  session_id    uuid,
  parent_run_id uuid,
  version       bigint NOT NULL,       -- 乐观锁
  created_at    timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL
);

CREATE TABLE run_events (               -- 工作流历史，追加写
  tenant_id uuid NOT NULL,
  run_id    uuid NOT NULL,
  seq       bigint NOT NULL,
  type      text NOT NULL,
  payload   jsonb NOT NULL,
  hash      bytea NOT NULL,
  PRIMARY KEY (run_id, seq)
) PARTITION BY RANGE (created_at);

CREATE TABLE tasks (                    -- 待执行的节点活动
  task_id      uuid PRIMARY KEY,
  tenant_id    uuid NOT NULL,
  run_id       uuid NOT NULL,
  node_id      text NOT NULL,
  attempt      int  NOT NULL,
  queue        text NOT NULL,
  run_at       timestamptz NOT NULL,   -- 重试、定时
  lease_owner  text,
  lease_until  timestamptz,
  UNIQUE (run_id, node_id, attempt)
);

CREATE TABLE timers   (...);           -- 定时器与超时
CREATE TABLE signals  (...);           -- 外部信号、回调
CREATE TABLE outbox   (...);           -- 待发布事件
```

**执行循环**：

1. Worker 用 `SELECT ... FOR UPDATE SKIP LOCKED` 领取到期任务，写入 `lease_until`，并以心跳续约。
2. 执行活动（调用 Capability Broker 或沙箱）。
3. 活动结束后，在**同一事务**中：写 `run_events`、更新 `runs`、计算解释器的下一步、插入后续 `tasks` 或 `timers`、写 `outbox`。
4. 租约过期的任务被其他 Worker 重新领取（因此活动必须幂等或带幂等键）。

**Go 实现要点**：

- 解释器是纯函数：`Next(state, event, flowVersion) → []Command`，不做 IO，便于单元测试与重放。
- 活动执行与解释器分离，解释器只产生命令，由引擎应用到数据库。
- 每个 Run 的状态推进串行化（乐观锁加 `run_id` 哈希分片），不同 Run 完全并行。
- 可以考虑使用成熟的 Go 基于 PostgreSQL 的队列库（例如 River）承担任务领取与重试的底层，减少自研面。需要在 P0 阶段做对比测试后决定。

### 7.6 幂等与副作用

| 场景 | 机制 |
|---|---|
| 同一 Command 因租约过期被重复执行 | 幂等键 `run_id:node_id`，Broker 去重表保存结果 |
| 外部系统不支持幂等键 | 连接器声明 `idempotency: none`，引擎对该节点设置 `max_attempts=1`，失败转人工 |
| 渠道消息重复投递 | Channel Gateway 以平台事件 ID 去重 |
| 重试 | 只重试被分类为"可重试"的错误，错误分类由连接器声明 |

### 7.7 补偿（Saga）

- 有副作用节点可声明 `compensate`。
- Run 失败或被取消时，引擎按**逆序**执行已成功节点的补偿。
- 补偿本身也是幂等活动，并有独立重试策略。
- 无法补偿的节点在设计器中标红，发布时提示"此流程包含不可逆操作，需要审批策略"。

### 7.8 版本与迁移

- FlowVersion 不可变，发布即固化。
- 运行中的 Run 继续使用原版本。
- 迁移策略：默认不迁移；管理员可选择"在下一个 Wait 点迁移"，系统用静态检查判断两个版本在当前位置是否兼容，不兼容则拒绝。
- 灰度：Trigger 可按比例或按租户分流到新版本。

### 7.9 人工任务

- 一等实体，包含：任务内容、表单 Schema、受理人（用户、角色、动态表达式）、SLA、升级链、委托、会签或或签。
- 通过渠道推送审批卡片，回调进入 Channel Gateway，转成 Signal。
- 卡片按钮使用一次性签名令牌，绑定当前受理人和目标人工任务；回调进入 Channel Gateway 后以持久 Signal 交给 Workflow Engine。
- 审批人身份必须经由渠道身份映射到平台 Principal，不能信任卡片中的自报用户名；Engine 消费前重验任务状态和受理人。
- 超时默认策略为"升级"或"拒绝"，不得默认通过。

### 7.8 为什么不是直接用 Temporal

| 维度 | 自研 PG 解释器 | Temporal |
|---|---|---|
| 私有化部署 | 只需 PostgreSQL | 需额外部署集群与存储，运维重 |
| 可视化与静态分析 | 天然支持（DSL） | 代码即工作流，可视化需另做 |
| 表达力 | 受 DSL 限制 | 完整编程语言 |
| 规模上限 | 取决于 PG 分片，千万级 Run 需要设计 | 久经验证 |
| 开发风险 | 调度、租约、定时器要自己做对 | 低 |

初始结论是自研解释器与可视化 DSL 匹配；P0 风险缓解已按约执行，100k 完整执行负载通过状态与回放一致性检查，但峰值仅 1,220.3 tasks/s，调度 P95 为 3.585s，未达到 3,000 tasks/s 与 200ms 门槛。依据 A1 §7.8 后备路线，2026-12-16 将 D4 改为 Temporal 执行后端，保留 DSL、纯函数 Interpreter 与设计器不变；部署、恢复和适配器验收列入 P1。完整裁决见 docs/changes/P0-G2-workflow-backend.md。

---

## 8. Agent 节点：有界的智能

### 8.1 设计立场

Agent 节点不是"小型自主系统"，而是一个**有预算、有契约、可复盘的概率性函数**：

```text
(输入, 上下文授权, 能力白名单, 预算) → 满足 Schema 的输出 | 失败 | 转人工
```

### 8.2 Agent 定义

```yaml
apiVersion: agent/v1
kind: AgentDef
metadata: { name: contract-reviewer, version: 5 }
model_policy:
  primary: { tier: reasoning }          # 抽象档位，由路由器映射到具体模型
  fallback: [{ tier: standard }]
  data_residency: cn-only
instructions: prompts/contract_reviewer.md
capabilities:                           # 白名单，默认空
  - kb.search@1                         # 只读
  - doc.extract_clauses@1               # 只读
limits:
  max_steps: 6
  max_tool_calls: 10
  max_tokens: 40000
  max_cost_cny: 3.0
  timeout: 180s
  delegation: none                      # 默认禁止委派
output:
  schema: schemas/contract_risk.json
  on_schema_violation: { retry: 2, then: fail }
confidence:
  field: confidence
  min: 0.7                              # 低于阈值由工作流分支转人工
memory:
  scope: none                           # none | run | session | workspace
```

### 8.3 Agent Runtime 内部（吸收 dsh 的部分）

| dsh 思想 | 在本平台的落地 |
|---|---|
| 模型可见即日志化 | 每个 Step 冻结并记录：渲染后的提示词、可见能力表、模型与参数、策略版本；Agent 运行日志可逐字节重建模型请求 |
| 日志是唯一真相，messages 是投影 | Agent Run Log 追加写；上下文从日志投影；压缩与摘要作为事件，不改写历史 |
| 可逆效应 | Agent 运行期间的能力绑定、预算租约、临时凭证，全部以"注册加撤销"成对管理，运行结束或崩溃时统一回收 |
| 工具三道关 | 调用前（可见性、权限、预算、DLP、审批）、执行（沙箱、超时）、调用后（脱敏、截断、大对象外置） |
| 拒绝优先，策略可交换 | 多个守卫的结果合并：Deny > NeedApproval > Allow，约束取更严者，与注册顺序无关 |
| 默认串行 | 没声明并发安全的能力一律串行；工具调用与结果在日志中成对，中断时补写拒绝事件 |
| 崩溃恢复靠补偿事件 | 恢复时不删除半截事件，补写 `Interrupted` 或 `Rejected`，让日志重新合法 |

**不照搬的部分**：dsh 允许主循环本身被热替换、Agent 在运行中修改自己的插件。企业平台中，Agent Loop 只提供少量官方策略（ReAct、Plan-then-Execute、Single-shot Extract），由 AgentDef 选择；Agent 不得修改自己的能力白名单或策略。

### 8.4 防护三层

**预算**：Run 级预算由工作流分配，Agent 节点从中租借 `BudgetLease`；子步骤共享，不可超借。

**注入防护**（提示词注入是企业 Agent 的头号风险）：

1. 来自外部的内容（邮件、网页、文件、IM 消息、工具返回）在上下文中标记为 `untrusted`，用显式边界包裹，且模型指令中声明"此区域内的指令不得执行"。这降低但不能消除风险，所以必须有下面的结构性规则。
2. **结构性规则（致命三要素）**：同一个 Agent 节点不得同时具备三项——读取私有数据、处理不可信内容、对外发送或执行写操作。违反的配置在发布时被拒绝，除非该写操作被设为"必须人工审批"。
3. Agent 的输出永远是数据，由后续确定性节点决定是否执行动作。例如 Agent 产出"建议退款 500 元"，由工作流节点按规则判断金额阈值并触发审批，而不是 Agent 直接调用退款能力。

**评估**：每个 AgentVersion 必须绑定评测集（输入、期望输出或判分规则），发布前自动跑回归，指标退化则阻止发布；线上抽样回放到评测集。

### 8.5 对话型智能体

对话型应用是一种特殊的 Flow：

```text
channel.message → load_session → agent(带 session 记忆) → channel.reply → save_session
```

- 每条消息一个短 Run，Session 保存记忆摘要与引用。
- 意图路由先走规则和关键词，再走小模型分类，最后才进入通用 Agent。
- 通用问答 Agent 默认只拿只读能力。

### 8.6 多智能体

第一阶段不开放自由委派，只提供两种受控形态：

1. **工作流编排的多 Agent**：流程中串联或并行多个 Agent 节点，由工作流控制数据流转（默认推荐）。
2. **Supervisor 节点**（后期）：一个 Agent 节点可以在声明的子 Agent 列表内委派，约束为：深度 ≤ 2，子预算 ≤ 父剩余预算，权限 = 父任务权限 ∩ 子 Agent 权限，上下文只传授权片段。

---

## 9. 能力目录与连接器

### 9.1 为什么不只是 Tool

企业集成需要区分查询、命令、事件、资源，它们的幂等、缓存、风险与权限语义不同。平台以 **Capability** 作为统一抽象，Agent 的 Tool 和工作流的 capability 节点都由它派生。

```yaml
id: crm.update_opportunity
version: 2
kind: command                 # query | command | event | resource | activity
provider: plugin://crm-connector@1.4.0
input_schema:  schemas/crm/update_opportunity.in.json
output_schema: schemas/crm/update_opportunity.out.json
required_permissions: [crm:opportunity:write]
data_class: internal           # public | internal | confidential | restricted
risk: medium
idempotency: key               # key | natural | none
side_effects: [crm.opportunity]
compensation: crm.revert_opportunity@2
retry_class:
  retryable: [429, 503, timeout]
  fatal: [400, 403, 404]
rate_limit: { per_tenant: 50/s }
cost: { unit: call, price: 0 }
approval_hint: amount_threshold
agent_visible: true            # 是否允许暴露给 Agent
```

### 9.2 Connector

一个 Connector 打包：

- 一组 Capability（Query、Command、Event、Resource）。
- 认证方式（OAuth2、API Key、服务账号），凭证存 Vault，运行时由 Secret Broker 下发短期凭证。
- 事件订阅（Webhook 注册、轮询、消息队列）。
- 健康检查与限流。

**从 OpenAPI 导入**：设计器支持导入 OpenAPI 文档，自动生成能力草稿，人工补全幂等、风险、数据密级、补偿后再发布。这是"开箱即用"的重要入口，也避免"全靠写代码"。

### 9.3 Capability Broker

所有能力调用的唯一入口，职责：

1. 校验 `ExecContext`（租户、主体、预算、截止时间）。
2. 策略判定（RBAC、ABAC、数据密级、审批）。
3. 幂等去重与结果缓存（Query 可缓存）。
4. 限流、熔断、重试分类。
5. 取凭证并转发到 Provider（插件、远程服务、内置实现）。
6. 输出脱敏与审计。

插件之间不得直接互调，必须经 Broker，这样权限与审计不可绕过。

### 9.4 Agent 可见性

Capability 默认 `agent_visible: false`。只有显式开启，且被 AgentDef 白名单引用，且通过策略，才会出现在模型的工具表里。写操作类能力默认要求审批或由工作流节点承接。

---

## 10. 渠道网关

### 10.1 职责边界

Channel Gateway 只做：**验签、快速 ACK、去重、标准化、投递到总线、出站格式转换与限流重试**。它不决定哪个流程处理消息，不持有业务系统凭证。

### 10.2 标准事件

```go
type InboundEvent struct {
    EventID      string          // 平台生成，用于去重
    PlatformID   string          // 渠道原始事件 ID
    TenantID     string
    Channel      string          // feishu | dingtalk | wecom | slack | teams | web | api
    Conversation ConversationRef // 类型：dm/group/thread，ID，成员快照版本
    Sender       ChannelIdentity // 渠道用户 ID，之后映射为 PrincipalID
    Kind         EventKind       // message | edit | recall | card_action | member_change | file
    Content      []ContentPart   // text/image/file/audio/card_action
    ReplyTo      *MessageRef
    Mentions     []Mention
    OccurredAt   time.Time
    RawRef       ObjectRef       // 原始报文存对象存储
}
```

### 10.3 需要专门处理的渠道问题

| 问题 | 处理方式 |
|---|---|
| Webhook 重复、乱序 | 以 `PlatformID` 去重，按会话序号或时间戳容忍乱序，编辑与撤回作为独立事件 |
| 3 秒内必须响应 | 立即 ACK，异步处理，处理中可发"处理中"占位消息 |
| 流式输出与平台限频 | 合并 delta，按平台节流更新同一条消息；不支持编辑的渠道改为最终一条 |
| 群聊唤醒 | 默认仅 `@机器人` 或命中指定关键词才触发，避免读取全群消息；群消息保留期与可见范围遵守租户策略 |
| 身份映射 | 渠道用户映射到企业身份（通过 SSO、SCIM、手机号或邮箱绑定），未绑定用户只能使用匿名低权限能力或被要求绑定 |
| 交互卡片回调 | 卡片携带一次性签名令牌，回调验证令牌与操作者身份后转成 Signal |
| 主动发送 | 必须有"允许主动联系"的授权，且受频控 |
| 出站失败 | 指数退避重试，超过阈值转站内通知，并记入审计 |
| 多渠道同一人 | 以 Principal 为中心合并，Session 可以跨渠道续接（需用户确认） |

### 10.4 适配器形态

- 官方适配器：首批只做飞书（钉钉、企业微信、Slack、Teams 进需求池，不排期），以 TS 实现，运行在 Plugin Host 中（因为各平台 SDK 以 JS 为主）。入站支持部署用 Webhook；本地开发可选由应用主动建立的长连接，两者进入同一 Gateway 处理管线。
- 自定义适配器：用户可以上传（例如接入内部 IM），实现统一的 `ChannelAdapter` 协议，运行在沙箱中，只能访问其被授权的渠道密钥。
- Gateway 内核（去重、路由、限流、重试）在 Go，保证高吞吐与一致性。

---

## 11. 插件系统与用户代码执行

这是本平台风险最集中的部分。**设计假设：所有用户代码都是恶意的。**

### 11.1 可扩展点

| 扩展点 | 说明 | 运行形态 |
|---|---|---|
| Code Node | 流程中的一段 TS/JS（后期 Python）函数 | 短时沙箱调用 |
| Capability Provider | 提供一组能力（连接器） | 长驻 Plugin Host |
| Channel Adapter | 渠道适配 | 长驻 Plugin Host |
| Agent Tool | 暴露给 Agent 的自定义工具（本质是 Capability） | 同 Provider |
| Transform / Policy 表达式 | 轻量纯函数 | CEL 或 WASM |
| UI 扩展 | 设计器中的自定义节点配置面板 | 前端沙箱 iframe |

### 11.2 三级隔离模型

| 等级 | 适用 | 技术 | 特点 |
|---|---|---|---|
| T0 内置 | 官方核心能力 | Go 进程内 | 随平台发布，滚动升级，不接受第三方 |
| T1 轻量 | 表达式、数据转换、小函数 | CEL，或 WASM（Go 侧使用 wazero 这类纯 Go 运行时） | 微秒到毫秒启动，无网络、无文件，强资源限制 |
| T2 通用 | TS Code Node、连接器、适配器 | 容器加 gVisor，或 Kata/Firecracker 类 microVM，内部用 Deno 或 Node 运行 | 隔离强，支持网络与 SDK 生态，需要预热池 |
| T3 远程 | 已有微服务、Python AI 服务、Java 系统 | 通过 mTLS 的远程协议，平台不托管代码 | 由客户自己负责隔离，平台只做鉴权与审计 |

**默认规则**：用户上传的代码一律 T2；只有通过 CEL 或纯函数限制的才可降到 T1；T0 仅官方。

### 11.3 隔离边界与复用策略

- **租户是沙箱的隔离边界**：不同租户的代码绝不共享同一个沙箱（内核层隔离）。
- **同租户内**：Code Node 每次调用使用新的进程或 V8 隔离（Isolate），调用之间不保留内存与文件状态；长驻插件使用独立容器。
- **沙箱池**：为活跃租户预热沙箱，空闲回收。冷启动延迟是需要测量的核心指标，目标值（待 P0 验证）：预热命中时 Code Node 额外开销 < 100ms，冷启动 < 2s。
- 运行时的语言权限模型（例如 Deno 的 `--allow-*` 标志）只作为**第二层防护**，不能代替内核级隔离。

### 11.4 沙箱约束

| 资源 | 默认限制 | 可由策略调整 |
|---|---|---|
| CPU | 0.5 核，突发 1 核 | 是 |
| 内存 | 256 MB | 是（上限由套餐决定） |
| 执行时间 | Code Node 30s，Provider 调用 60s | 是 |
| 磁盘 | 临时目录 64 MB，只读根文件系统 | 是 |
| 进程数、文件描述符 | 严格上限，禁止 fork 炸弹 | 否 |
| 网络 | 默认完全禁止 | 通过出站白名单开放 |
| 输出大小 | 标准输出与返回值 ≤ 1 MB，超出转对象存储 | 是 |
| 系统调用 | gVisor 或 seccomp 过滤 | 否 |

### 11.5 网络出站

沙箱内没有任何直接外网路由，所有出站经 **Egress Proxy**：

1. 按租户、插件声明的域名白名单放行。
2. 强制 TLS，记录目标域名、字节数、响应码（不记录正文）。
3. 默认阻断私网段、链路本地地址、云元数据地址（如 `169.254.169.254`）。
4. 防 DNS 重绑定：代理自行解析并锁定 IP。
5. 响应体大小与速率限制。
6. 对敏感密级数据的出站可启用 DLP 检查。

### 11.6 凭证注入

- 插件代码**永远拿不到长期密钥**。它在 `manifest` 中声明需要的 `secret scope`，经策略批准后，Secret Broker 为单次调用下发短期令牌，只在调用期间存在于沙箱内存中。
- 更优做法：由 Egress Proxy 在出站请求上注入认证头（插件只写逻辑，从不接触密钥），适用于大部分 HTTP API。
- 密钥不进入日志，不进入模型上下文，不进入错误堆栈（Broker 输出统一脱敏）。

### 11.7 供应链安全

| 环节 | 措施 |
|---|---|
| 提交 | 代码包含 `manifest.yaml` 和锁文件；禁止未锁定的依赖 |
| 构建 | 在**无网络或仅允许内部镜像源**的构建沙箱中安装依赖与打包，输出不可变制品与 SBOM |
| 扫描 | 依赖漏洞扫描、恶意包特征检测（安装脚本、混淆、已知恶意包名）、密钥泄漏扫描 |
| 签名 | 制品签名与校验和，运行时验证 |
| 权限审查 | 静态分析 manifest 的权限、出站域名、能力声明，超出租户策略即拒绝 |
| 发布 | 工作空间内私有发布无需审核；跨租户共享或进入市场需人工审核 |
| 撤销 | 发现恶意版本时，平台可全局封禁某摘要，并终止所有运行中的实例 |

### 11.8 插件清单与协议

```yaml
apiVersion: plugin/v1
id: acme.crm-connector
version: 1.4.0
runtime: { language: typescript, engine: deno, entry: dist/main.js }
requires_platform: ">=1.2.0 <2.0.0"
provides:
  capabilities: [crm.search_customer@1, crm.update_opportunity@2]
  events: [crm.opportunity_created]
permissions:
  egress: [api.acme-crm.com]
  secrets: [crm_oauth]
  data_class_max: confidential
resources: { cpu: 0.5, memory: 256Mi }
```

平台与插件使用统一协议（Connect RPC 或 gRPC，本机通过 unix socket 或 vsock，跨节点用 mTLS）：

```protobuf
service PluginHost {
  rpc Describe(DescribeReq)       returns (Manifest);
  rpc Activate(ActivateReq)       returns (ActivateResp);   // 注册能力，返回实例 ID
  rpc Deactivate(DeactivateReq)   returns (DeactivateResp); // 停止接收，清理资源
  rpc Health(HealthReq)           returns (HealthResp);
  rpc Invoke(InvokeReq)           returns (InvokeResp);     // 携带 ExecContext
  rpc InvokeStream(InvokeReq)     returns (stream InvokeEvent);
  rpc Subscribe(SubscribeReq)     returns (stream BusinessEvent);
  rpc Reconfigure(ReconfigReq)    returns (ReconfigResp);
}
```

### 11.9 生命周期与"能力热切换"

借用 dsh 的可逆效应思想，管理插件实例的生命周期：

```text
Pending → Activating → Active → Draining → Retired
              │                     │
              └→ Failed(回滚已注册)  └→ RetireFailed(隔离并告警)
```

**升级流程（不卸载代码，只切换路由）**：

1. 启动新版本实例，执行 `Activate`，通过 `Health`。
2. Capability Broker 将新请求路由到新版本（支持百分比灰度）。
3. 旧实例进入 `Draining`：不再接收新请求，等待在途调用完成或超时。
4. 旧实例 `Deactivate` 后销毁沙箱。
5. 回滚即反向操作。

**可逆效应在 Go 侧的使用**：Plugin Host Manager 以栈记录每个实例注册过的路由、订阅、定时器、连接、临时凭证，失败或退休时逆序撤销。这样"幽灵路由""残留订阅"之类的泄漏不会发生。

### 11.10 开发者体验

| 工具 | 功能 |
|---|---|
| `harness init` | 生成插件脚手架（manifest、类型定义、示例测试） |
| `harness dev` | 本地模拟平台，热重载，使用 mock 的 ExecContext 与 Broker |
| `harness test` | 基于录制的 Run 日志做回放测试 |
| `harness lint` | 校验 manifest、权限、Schema |
| `harness publish` | 提交到构建服务，返回制品与扫描报告 |
| TS SDK | 类型安全的 `defineCapability`、`defineChannelAdapter`、`ctx.http`（经代理）、`ctx.secrets`、`ctx.log` |

TS SDK 示例：

```typescript
import { defineCapability } from "@harness/sdk";

export default defineCapability({
  id: "crm.search_customer",
  version: 1,
  kind: "query",
  input: { type: "object", properties: { keyword: { type: "string" } }, required: ["keyword"] },
  async handler(ctx, input) {
    const res = await ctx.http.get("https://api.acme-crm.com/customers", {
      query: { q: input.keyword },
      auth: "crm_oauth",          // 由代理注入凭证，代码看不到令牌
    });
    return { items: res.json().items };
  },
});
```

---

## 12. 安全与治理

### 12.1 威胁模型

| 威胁 | 攻击面 | 主要防护 |
|---|---|---|
| 沙箱逃逸 | 用户代码 | gVisor 或 microVM，只读根，最小 syscall，租户独占内核边界 |
| 跨租户数据访问 | 插件、Agent、查询 | 租户 ID 强制写入所有数据访问，行级隔离，Broker 校验，密钥按租户 |
| 内网探测与 SSRF | 出站请求 | Egress Proxy，私网与元数据阻断，DNS 锁定 |
| 提示词注入 | 外部内容进入 Agent | 不可信内容标记，致命三要素规则，Agent 输出只是数据，高风险动作走审批 |
| 权限提升 | 委派、插件互调 | 权限取交集，所有调用经 Broker，守卫拒绝优先 |
| 供应链投毒 | 依赖、插件 | 锁文件、构建隔离、扫描、签名、全局封禁 |
| 凭证泄漏 | 日志、模型上下文、错误 | 凭证不落插件，输出脱敏，DLP |
| 资源滥用与成本攻击 | 死循环、巨量 token | 预算租约，配额，限流，熔断 |
| 审计抵赖或篡改 | 日志 | 哈希链、写一次存储、独立审计库 |
| IM 身份冒充 | 渠道事件 | 验签、身份映射、卡片一次性令牌 |

### 12.2 权限模型

三层叠加，**任何一层 Deny 即拒绝**：

1. **RBAC**：租户、工作空间、应用级角色（管理员、设计者、开发者、运行者、审批者、审计员）。
2. **ABAC**：属性条件，包括数据密级、金额、部门、时间、渠道、风险等级。使用 CEL 表达；复杂企业策略可对接 OPA/Rego。
3. **能力级策略**：每个 Capability 声明的权限、密级、风险，与 Principal 的授权取交集。

**Principal 传播**：流程默认以"触发者身份"执行（用户在飞书触发，则以其权限访问 CRM）；也可配置"服务账号身份"，但必须显式声明并经审批。Agent 节点永远不会比所在 Run 的 Principal 权限更大。

### 12.3 数据分级与模型路由

数据有 `public / internal / confidential / restricted` 四级。上下文密级是其中数据的**最大值**，模型路由必须满足：

| 数据密级 | 可用模型范围（示例策略，可按租户改） |
|---|---|
| public / internal | 外部模型 API 或私有模型 |
| confidential | 仅境内合规模型或私有部署模型，并启用脱敏 |
| restricted | 仅私有部署模型，或禁止进入 Agent 节点 |

### 12.4 审批

审批是一等能力。**哪些动作需要审批由策略决定**，不写在流程里也能生效：例如"所有金额 > X 的 Command""所有向外部邮箱发送的消息""所有 restricted 数据的导出"。

规则：无响应默认拒绝；审批人不能是发起人（可配置例外）；审批内容必须展示完整参数与风险；高风险支持双人会签；结果写入审计。

### 12.5 审计

- 审计事件由 Broker、Gateway、Workflow、Agent Runtime 统一发出，包含：主体、租户、动作、资源、结果、策略版本、TraceID、数据密级。
- 事件序列使用哈希链，每日生成锚点（可选写入外部时间戳服务或客户指定的 WORM 存储）。
- 支持按 Run 导出审计包：触发消息、流程版本、每个节点的输入输出摘要、Agent 的完整请求与响应、审批记录、副作用清单。
- 保留期按租户与合规要求配置；对个人信息的删除请求通过"加密擦除"（销毁该主体数据的密钥）与保留义务协调。

---

## 13. 数据架构

### 13.1 四类日志

| 日志 | 记录 | 写入方 | 默认保留（可配置） |
|---|---|---|---|
| Interaction Log | 渠道消息、编辑、撤回、卡片操作 | Channel Gateway | 90 天至 1 年 |
| Workflow History | Run 状态迁移、节点结果、重试、等待、补偿 | Workflow Engine | 1 年 |
| Agent Run Log | 提示词快照、模型请求响应、工具调用、策略决策 | Agent Runtime | 1 年，可配置压缩 |
| Audit Log | 访问与变更审计 | 各服务经 audit-service | 3 至 7 年，视合规 |

共用事件基础设施（统一 envelope：tenant、seq、type、schema_ver、hash、prev_hash、payload 或对象引用），但 Schema 各自演进。

### 13.2 存储

| 数据 | 存储 |
|---|---|
| 元数据、流程定义、Run 状态、任务队列 | PostgreSQL（按 tenant_id 分区或哈希分片） |
| 事件日志 | PostgreSQL 分区表（热数据）加对象存储归档（冷数据） |
| 大文本、文件、工具大输出、沙箱制品 | S3 兼容对象存储，事件内仅保存 URI、sha256、大小、加密密钥 ID |
| 限流、会话锁、渠道去重短期键 | Redis |
| 事件总线与异步通知 | NATS JetStream（默认），大规模可替换 Kafka |
| 向量与检索 | pgvector 起步，规模大时可换 OpenSearch 或 Milvus |
| 密钥 | Vault 或云 KMS，平台只存引用 |

### 13.3 多租户隔离

- 所有表带 `tenant_id`，启用 PostgreSQL 行级安全（RLS）作为兜底，应用层强制附带租户条件。
- 租户级加密密钥（信封加密），支持客户自带密钥（BYOK）。
- 大客户或高合规客户可选择独立数据库或独立集群（"单元化"部署）。
- 沙箱、Egress Proxy 凭证、对象存储前缀、Redis 键空间均按租户命名。

---

## 14. 部署与运维

### 14.1 部署形态

| 形态 | 说明 |
|---|---|
| 开发模式 | 单二进制 `harness serve --all`，只用 PostgreSQL 16+（开发环境用容器起 PG），沙箱使用本地容器或受限进程，仅供开发 |
| 标准生产 | Kubernetes + Helm，PostgreSQL，对象存储，NATS，Vault，沙箱节点池使用 gVisor 运行时 |
| 高安全 | 沙箱节点池使用 Kata 或 Firecracker 类 microVM（需要支持嵌套或裸金属 KVM），独立单元化租户 |
| 私有化离线 | 镜像与模型本地化，依赖镜像仓库内置，无外网构建 |

### 14.2 容量与扩展

| 层 | 扩展依据 |
|---|---|
| api / channel-gateway | QPS，无状态 |
| workflow-engine | 待执行任务数，按 `run_id` 哈希分片的 Worker |
| agent-runtime | 活跃 Agent 执行数，受模型限流约束 |
| sandbox 节点池 | 并发沙箱数，预热池水位 |
| PostgreSQL | 分区、读副本；超大规模按租户分库 |

### 14.3 SLO（目标，待压测校准）

| 指标 | 目标 |
|---|---|
| 渠道事件 ACK 延迟 | P99 < 500ms |
| 工作流节点调度延迟（非等待） | P95 < 200ms |
| Run 丢失率 | 0 |
| 有副作用节点重复执行率 | 在幂等契约内为 0 |
| 审批卡片送达 | P95 < 5s |
| Code Node 预热命中额外开销 | < 100ms |

### 14.4 可观测性

- **Trace**：一个 Trigger 对应一条 Trace，Run、节点、Agent Step、能力调用、沙箱调用均为 Span；TraceID 写入各类日志。
- **Metrics**：Run 数与状态、节点耗时与失败率、等待队列深度、租约过期次数、Agent token 与费用、模型错误率、沙箱冷启动率、Egress 阻断次数、插件状态分布。
- **必须告警**：补偿失败、插件退休失败、日志哈希链断裂、Run 租约反复过期、DLP 高危命中、租户成本异常、沙箱资源逃逸告警、渠道出站失败率升高。

### 14.5 成本治理

每个租户、工作空间、应用都有预算；Run 开始时预估（静态分析 Agent 节点预算上限），运行时扣减；超额时按策略"暂停、降级到便宜模型、转人工"。成本报表按应用、流程、节点、模型维度拆分。

---

## 15. 产品面：开箱即用的关键

| 模块 | 内容 |
|---|---|
| 可视化设计器 | 拖拽画布，节点配置，表达式助手，Schema 表单生成，实时静态检查（权限、循环、预算、不可逆操作提示），一键试运行并查看逐节点输入输出 |
| 运行监控 | Run 列表、时间线、失败重试、手动恢复、重放、对比版本 |
| 模板市场 | 预置：合同审查、客服工单分类、销售跟进、IT 助手、周报汇总、发票核对；每个模板带连接器依赖清单与评测集 |
| 连接器库 | 首批：HTTP/OpenAPI、数据库（PG/MySQL）、邮件、文件、知识库、飞书/钉钉/企微，一个 CRM |
| Agent 工坊 | 提示词编辑、能力选择、预算设置、评测集管理、版本对比 |
| 策略中心 | 可视化配置审批规则、数据分级、出站白名单、模型路由 |
| 审计中心 | 按 Run 查询、导出审计包 |
| 开发者门户 | SDK 文档、插件管理、构建与扫描报告 |

**设计器与引擎共用同一份 DSL Schema 与静态分析库（Go 编译为 WASM 供前端复用，或前端使用生成的校验器）**，避免"设计器通过、引擎拒绝"的割裂。

---

## 16. Go 工程实现

### 16.1 仓库结构

```text
harness/
  cmd/
    harness/               # 统一入口：serve、worker、migrate、cli 子命令
  internal/
    platform/
      tenant/ identity/ policy/ secret/ budget/ audit/
    workflow/
      dsl/                 # Schema、解析、静态分析
      interpreter/         # 纯函数解释器：Next(state, event) -> commands
      engine/              # 任务领取、租约、定时器、outbox
      humantask/ saga/
      port/                # Workflow Port，便于替换后端
    agent/
      runtime/ loop/ context/ projection/ eval/
      toolpipeline/        # 三道关
    capability/
      catalog/ broker/ idempotency/
    channel/
      gateway/ dedupe/ identitymap/ render/
    plugin/
      hostmanager/ lifecycle/ effects/ protocol/
    sandbox/
      manager/ pool/ gvisor/ microvm/ egressproxy/
    build/                 # 构建、扫描、签名
    llm/
      router/ providers/
    eventlog/              # 统一 envelope、哈希链、分区、归档
    storage/               # postgres, objectstore, redis, nats
    telemetry/
  pkg/
    sdk-go/                # 内置插件与测试用 SDK
    protocol/              # protobuf 定义
  sdk/
    typescript/            # @harness/sdk
  web/                     # 设计器与控制台
  deployments/ helm/ docs/
```

### 16.2 关键接口

```go
// 解释器：无 IO，纯函数，可重放
type Interpreter interface {
    Next(st RunState, ev Event, fv *FlowVersion) ([]Command, error)
}

// 工作流引擎后端抽象，可由自研 PG 引擎或 Temporal 适配器实现
type WorkflowBackend interface {
    Start(ctx context.Context, req StartRun) (RunID, error)
    Signal(ctx context.Context, run RunID, sig Signal) error
    Cancel(ctx context.Context, run RunID, reason string) error
    Query(ctx context.Context, run RunID) (RunView, error)
}

// 能力调用唯一入口
type Broker interface {
    Invoke(ctx context.Context, ec ExecContext, cap CapabilityRef, in []byte) (Result, error)
}

// 可逆效应：插件与 Agent 运行期资源的统一撤销机制
type Disposer func(context.Context) error

type EffectScope struct {
    mu    sync.Mutex
    stack []Disposer
}

func (s *EffectScope) Do(fn func() (Disposer, error)) error {
    d, err := fn()
    if err != nil {
        return err
    }
    s.mu.Lock()
    s.stack = append(s.stack, d)
    s.mu.Unlock()
    return nil
}

// Close 逆序撤销，收集所有错误；任何失败都进入 RetireFailed 并告警
func (s *EffectScope) Close(ctx context.Context) error {
    s.mu.Lock()
    defer s.mu.Unlock()
    var errs []error
    for i := len(s.stack) - 1; i >= 0; i-- {
        if err := s.stack[i](ctx); err != nil {
            errs = append(errs, err)
        }
    }
    s.stack = nil
    return errors.Join(errs...)
}
```

### 16.3 并发模型

- **Run 推进**：同一 Run 串行（乐观锁加分片），不同 Run 并行。
- **任务执行**：每个队列一个有界 Worker 池，按租户做公平调度（加权轮转），防止单租户占满。
- **Agent 流式输出**：每个执行一个 goroutine，使用带缓冲 channel 与背压；取消通过 `context` 传播到模型请求与沙箱。
- **配置与插件状态变化**：Plugin Host Manager 使用单写者 reconcile 循环，读路径使用不可变快照，避免长时间持有大锁。
- **所有 goroutine 必须绑定 `ExecContext` 的截止时间**，并在测试中用 goroutine 泄漏检测（例如 goleak）。

### 16.4 技术栈

| 层 | 选型 |
|---|---|
| 语言 | Go 1.23+ |
| RPC | Connect RPC（兼容 gRPC）加 REST 网关 |
| 数据库 | PostgreSQL 16+（pgx 驱动，sqlc 生成查询） |
| 任务与队列 | PG 队列（自研或 River），NATS JetStream 作为事件总线 |
| 表达式与策略 | CEL（cel-go）；可选 OPA |
| WASM | wazero |
| 沙箱 | containerd + gVisor；高安全用 Kata 或 Firecracker 类 microVM |
| 插件运行时 | Deno 或 Node（在沙箱内），TS SDK |
| 观测 | OpenTelemetry、Prometheus、Grafana、Loki |
| 密钥 | Vault 或云 KMS |
| 前端 | React + 流程画布库（如 React Flow） |

---

## 17. 测试策略

| 层级 | 做法 |
|---|---|
| 解释器 | 纯函数属性测试：任意事件序列下状态机不变量成立（无卡死、无重复调度） |
| 引擎 | 混沌测试：随机杀进程、断库、租约过期，断言 Run 最终状态与副作用次数 |
| 回放 | 录制真实 Run 的事件日志，用固定的模型响应与能力结果重放，断言每一步命令一致 |
| Agent | 评测集回归（准确率、Schema 合规率、成本、步数），发布门禁 |
| 安全 | 沙箱逃逸与越权红队、SSRF 用例集、提示词注入用例集、依赖投毒演练 |
| 渠道 | 各平台的重复、乱序、超时、撤回、卡片回调录制回放 |
| 性能 | 10 万并发 Run、1 万并发等待、沙箱冷启动压力 |
| 合规 | 审计包完整性、哈希链校验、数据删除流程 |

---

## 18. 风险与取舍

| 风险 | 影响 | 缓解 |
|---|---|---|
| 自研工作流引擎的正确性 | 数据错乱、重复执行 | 解释器纯函数化，混沌与重放测试，P0 压测，保留 Temporal 后备 |
| 沙箱成本与冷启动 | 体验和利润 | 预热池，调用复用策略，分级隔离，T1 承担大量轻量任务 |
| 用户代码导致的安全事件 | 品牌与合规风险 | 默认全禁网络，出站代理，强隔离，红队测试，全局封禁能力 |
| DSL 表达力不足 | 用户被迫写大量代码节点 | 丰富内置节点，OpenAPI 导入，Code Node 做逃生口，持续观察高频代码模式并提升为内置节点 |
| Agent 效果不稳定 | 客户信任 | 评测门禁，置信度转人工，输出 Schema，模板自带评测集 |
| 渠道平台政策与接口变化 | 适配器频繁失效 | 适配器为独立插件，版本化与契约测试，快速热切换 |
| 范围过大 | 交付延期 | 严格按路线图，先打通三个标杆场景 |
| 双语言（Go + TS）维护成本 | 工程复杂度 | 协议先行，代码生成，统一 CI，明确哪些模块禁止用 TS |

---

## 19. 路线图

以下人力与周期为**估算**，基于 8 到 12 名工程师的团队假设。

### P0：验证与原型（4 周）

- 工作流 PG 引擎原型：任务领取、租约、定时器、崩溃注入、10 万 Run 压测。结论决定自研或 Temporal。
- 沙箱原型：gVisor 加 Deno，测量冷启动与预热开销，Egress Proxy 雏形。
- 一个飞书适配器端到端：消息、去重、卡片回调。
- 确定 DSL v0 与 Event Schema v0。
- 出口标准：三项原型指标达标，关键决策 D3、D4、D7 获确认。

### P1：MVP（约 12 周）

- 工作流引擎：节点类型 capability、code、agent、switch、parallel、wait、human_task、channel.reply。
- Agent 节点：单次抽取与 ReAct 两种策略，预算，输出 Schema，Agent Run Log。
- Capability Catalog 与 Broker，幂等，基础策略（RBAC 加拒绝优先）。
- Channel Gateway：飞书加 Web/API。
- Code Node（TS，T2 沙箱），Egress Proxy，凭证注入。
- 设计器 v1：画布、试运行、静态检查。
- 控制台：租户、成员、密钥、Run 监控。
- 开发模式单二进制，Helm 部署。
- 出口标准：场景 A 在飞书端到端跑通，通过基础安全测试。

截至 2026-12-21：阶段 1 生产 Capability Broker 已实现并通过本地结构、依赖、租户隔离、manifest lint、race test、build、vet、PG16/JetStream workflow 集成和 Bald/Temporal mixed runtime 进程验收。生产调用链覆盖 Catalog、C13 v1 Authorizer、预算、限流、Provider 注册、持久 InvocationLedger、审计哈希链和补偿输入映射；验收证据见 P1-CR-34 至 P1-CR-39 与 `spec/acceptance/生产CapabilityBroker装配-验收.md`。应用 bootstrap 当前使用空 Provider 注册表，CRM、文档解析和知识库等真实外部 Provider 尚未接入；P1 MVP 出口标准仍未满足。

截至 2026-12-22：阶段 2 有界 Agent Runtime 已实现并通过全仓 Go race test、structure/dep/tenant/capability 检查、lint、vet、build 与 PG16/JetStream 容器集成。Agent task 使用 Run 的 `agent_versions` 快照加载不可变版本；模型/工具迭代受 AgentDef 与 Run/DSL 上限约束；工具只经 Capability Broker；逐步 `agent.step` 摘要及节点完成在同一 PG 事务提交。真实模型供应商、部署级模型/Schema 解析配置、跨 Agent 持久预算扣减及进程崩溃后的模型结果恢复未验证，阶段 3 场景 A 尚未开始。验收证据见 `spec/acceptance/有界Agent运行时-验收.md`。

截至 2026-12-22：阶段 3 场景 A 后端纵向切片已通过自动验收。Interpreter 对 Agent/Capability 输入和幂等键执行纯 CEL 值映射，节点输出以 `nodes.<id>.output` 暴露；人工决策与 retry timer 都在原子状态转换里恢复 Run 为 Running。合同批准、拒绝、瞬时失败后重试、重复投递和人工超时通过 PG16/JetStream 集成；生产 Broker 的一次性补偿证明绑定租户、Run、主体与固定策略，并将补偿来源写入哈希链审计。真实解析、CRM/补偿 Provider、模型质量与飞书送达仍未验证。验收证据见 `spec/acceptance/场景A合同审查后端闭环-验收.md`。

截至 2026-12-22：阶段 4 平台安全组件本地验收通过。`NewPluginSandboxPool` 将每次准入绑定到当前租户/工作区内精确摘要的 active+passed 安装；数据库拒绝未扫描激活，缺省网络为 DenyAll。Deno Host 权限检查、Ubuntu ARM64 runsc 生命周期与本地出站代理允许/拒绝路径均有自动化证据。sandbox-manager Bald 进程装配仍待 ADR-11；扫描器信任根、恶意插件逃逸红队和启用 cgroup 的目标 Linux 资源限制也未验证，阶段 4 尚未达到完整出口。验收证据见 `spec/acceptance/插件扫描与沙箱准入-验收.md`。

### P2：企业化（约 12 周）

- 飞书身份映射增强（SSO、SCIM）。
- 审批中心（会签、委托、升级），策略中心（ABAC、CEL）。
- 数据分级与模型路由，DLP。
- 审计中心与审计包导出，哈希链。
- Saga 补偿，流程灰度与迁移。
- 评测框架与发布门禁。
- 插件仓库、构建与扫描服务、签名。
- 多副本高可用、观测与告警。
- 出口标准：场景 B、C 跑通，完成一次外部安全评估。

### P3：生态与规模（持续）

- 模板与连接器市场（审核流程）。
- Supervisor 多 Agent（受控）。
- Python 运行时，microVM 沙箱档位，BYOK，单元化部署。
- Temporal Workflow Port adapter（G2 已裁决为首个生产后端；纳入 P1，完成部署、租户隔离、恢复与投影一致性门禁后方可用于生产）。
- 自助化的成本与容量报表。

**需求池（已确认但未排期）**：钉钉、企微适配器及身份映射/SSO/SCIM，Python 运行时，第三方插件市场分账。详见 B1 A1.2 与 B1 §WBS。

---

## 20. 与 dsh 的对照：采纳、改造、舍弃

| dsh 设计 | 本平台处理 | 原因 |
|---|---|---|
| 无特权内核，主循环也是插件 | 舍弃（全平台层面），Agent Loop 仅官方策略可选 | 企业需要可治理，不需要主循环被任意替换 |
| 配置补丁叠出最终插件树 | 改造：租户、工作空间、应用三层配置叠加，并提供 dump 最终配置 | 利于审计与排错 |
| 可逆效应、LIFO 撤销 | 采纳：用于插件实例与 Agent 运行期资源 | 避免泄漏，保证退休可靠 |
| 反应式依赖与两阶段退休 | 改造为 Draining 流程：先排空消费者再退休提供方 | 与"能力热切换"一致 |
| Realm 作用域 | 采纳为租户与工作空间解析链 | 同名能力在不同租户解析到不同实现 |
| 模型可见即日志化 | 采纳于 Agent Run Log | 审计与重放 |
| 工具三道关，拒绝优先，默认串行 | 采纳，并扩展到 Broker 全局 | 安全组合与顺序无关 |
| 崩溃恢复用补偿事件 | 采纳于 Agent Run Log，工作流层另用租约与重试 | 两类日志语义不同 |
| Agent 自我修改插件 | 舍弃 | 与企业变更管理冲突；仅允许"生成草稿，人工发布" |

---

## 21. 需要你确认或校正的问题

我已按假设推进，以下问题会实质改变设计，建议立项前确认：

1. **部署优先级**：首发是 SaaS 多租户，还是私有化交付？这决定沙箱后端（SaaS 需要 microVM 级隔离，私有化可选 gVisor）、单元化优先级和计费设计。
2. **合规目标**：是否需要等保、ISO 27001、SOC 2、数据不出境？是否必须使用国产模型与国密算法？
3. **首批业务系统**：首批渠道已确认只做飞书（钉钉、企微进需求池）；仍需确认首批要对接哪些系统（具体 CRM、ERP、OA、工单）。
4. **用户代码语言**：TS 优先是否可接受？Python 是否需要在 P2 之前提供（数据分析类场景需求很强）？
5. **客户代码的信任模型**：代码主要来自客户自己的员工（租户内部），还是会有第三方开发者上架到市场？后者需要更严的审核与分账体系。
6. **规模预估**：目标租户数、单租户日均 Run 数、峰值并发、平均 Run 时长，这决定 PG 引擎能否撑住、是否提前准备 Temporal。
7. **模型策略**：平台是否托管模型访问（统一计费），还是客户自带 Key？是否需要接入私有模型？
8. **设计器自研还是基于开源画布**：自研能力与团队前端人力如何？
9. **团队构成**：Go、TS、前端、安全各有几人？这决定路线图能否按 P1 十二周交付。
10. **商业模式**：按调用、按席位还是按资源计费？这会影响预算与计量模块的优先级。

---

## 22. 下一步

1. 校正第 21 节中的关键假设（至少确认 1、2、5、6 项）。
2. 启动 P0：两周完成工作流引擎崩溃注入与压测原型，同时并行做沙箱冷启动测量。
3. 定稿 DSL v0 与三个标杆场景的完整流程文件，作为全局验收用例。
4. 定义 `ExecContext`、Capability 契约、Plugin 协议（protobuf）的 v0 并评审。
5. 写出威胁模型评审会材料，邀请安全团队对第 11、12 节做设计评审。
6. 评估设计器方案（自研或基于开源画布），确定前端排期。
7. 输出 P1 的详细迭代计划与人员分配。
