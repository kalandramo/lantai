# B2 契约包（下）：C6 · C7 · C8 · C9 · C10 · cp/aud/ch 字段级 DDL

版本：v1.0 草案　｜　日期：2026-12-05　｜　前置：架构设计文档 v1.0、B1、C15、B2 契约包（上）（C2/C4/C5）

## 摘要

本包补齐 B2 的剩余五份契约和控制面、审计面、渠道面的字段级 DDL，与 C15 的目录和禁止清单一一对应。要点：

1. **Capability 是唯一调用单元**（C6）：副作用、幂等、补偿、风险、错误分类都是目录字段，注册时由 `make capability-lint` 校验，运行时由 Broker 强制。
2. **插件协议用 gRPC over Unix socket**（C7）：只有 `Invoke / Health / Drain` 三个方法，其余都是 `Invoke` 的参数，协议不为"将来"加方法。
3. **渠道网关只做五件事**（C8）：验签、去重、3 秒内 ACK、标准化、身份映射。飞书事实核对情况见 §4.1：事件订阅、签名、加密和握手已核对，文件下载、卡片回调和身份标识细节待测试应用联调。
4. **审计与流程日志分表、分链**（C10）：`wf.run_events` 按 Run 成链，`aud.audit_events` 按租户成链。
5. 新增一个 schema `ch`（渠道去重与身份映射），需要你批准（CR-05，见 §0.3）。

---

## 0. 读取范围、冲突与待你确认

### 0.1 本次读到的仓库内容

| 文件 | 状态 |
|---|---|
| 架构设计文档 v1.0 | 读到 §7.5 执行循环第 3 步"写入"，之后抓取被截断。§8 至 §21（含 §9 Capability、Agent、§16.1 目录、§21 开放问题）**我没读到** |
| B1 管理与需求包 | 读到场景 A 的 `write_back.compensate` 开头，之后被截断；场景 B、C、B3、B4、D1、D2、D6 正文**没读到** |
| 项目管理基线总览 | 全文 |
| C15、B2（上） | **不在仓库里**，只存在于本对话。请把它们提交进 `docs/`，否则团队按仓库执行时看不到约束 |

**后果**：C6 的字段只来自 D8、§7.2、§7.3、C15 §5.3 与场景 A 用到的能力。若架构文档 §9 已有字段表，以它为准，本文冲突处按 L1 修正。

### 0.2 我发现的新不一致

| # | 位置 | 问题 | 处理 |
|---|---|---|---|
| 1 | C15 §1 `internal/plugin/protocol` 注释"基于 bconf 生成" | 笔误，应为 buf 生成 | 已核对（官方事件订阅文档） |
| 2 | C15 §1 `appspec.json`、`bald/app` | 早期版本曾依赖 Q1 选型确认 | 已核对（event_id 重试需幂等处理） |
| 3 | 总览 §5.2、§3.3 C8 | 范围仍含钉钉、企微 | 已核对（订阅事件 v2 schema） |

### 0.3 需要你批准的变更

| 编号 | 变更 | 原因 |
|---|---|---|
| CR-05 | 新增 schema `ch`（`ch.inbound_events`、`ch.identity_bindings`） | 渠道去重与身份映射不属于 `wf`、`cp`、`aud` 任何一个，放进去会破坏各自的"写者唯一"约束 |
| CR-06 | `aud.audit_events` 的哈希链按租户分链，由 `aud.chain_heads` 行锁串行化 | 全局单链会成为单点；按 Run 分链则无法证明审计事件整体未被删除 |

CR-01 至 CR-04 已记录在决策日志并接受；本文件保留其历史提案说明，实施遵循决策日志与 C15 的当前口径。

### 0.4 验证说明

本包的 SQL、proto、OpenAPI、JSON Schema 我**没有**运行过（无 PG、`buf`、`sqlc`、校验器）。落地前由 CI 跑 `migrate up`、`sqlc generate`、`buf lint`、`buf breaking`、OpenAPI 校验，报错贴回给我修。凡标"估算""起始值"的数字都等 P0 实测。

---

# 第一部分　C6 Capability 契约规范

## 1. 概念与边界

- Capability 是平台唯一的可调用单元（D8）。工作流 `capability` 节点、Agent 工具调用、渠道发送、连接器方法，**都经 `broker.Broker.Invoke`**（C15 F4）。
- 子类型由 `side_effect` 字段表达，不是独立实体：
  - `none`：纯计算，无外部读写
  - `query`：读外部系统，可重试
  - `command`：写外部系统，必须声明幂等与补偿
  - Event（事件订阅）不是可被 `Invoke` 的能力，它在 `cp.capabilities.kind = 'event'` 下登记，只用于触发器绑定，不走 Broker 调用。
- 版本规则：`name@version`，version 为正整数。**已发布版本不可变**。兼容变更（新增可选输入、新增输出字段）发新版本，旧版本保留至无 Run 引用。

## 2. 能力清单文件（Manifest）字段

文件格式 YAML，存储为 JSON。注册时落到 `cp.capabilities`。

| 字段 | 必填 | 类型 | 说明 |
|---|---|---|---|
| `name` | 是 | string | `^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*){1,3}$`，如 `contract.update_status` |
| `version` | 是 | int | ≥ 1 |
| `kind` | 是 | enum | `invoke` \| `event` |
| `summary` | 是 | string | ≤ 120 字符，Agent 工具描述的来源 |
| `side_effect` | `invoke` 必填 | enum | `none` \| `query` \| `command` |
| `input_schema` | `invoke` 必填 | JSON Schema | Draft 2020-12，`additionalProperties: false` |
| `output_schema` | `invoke` 必填 | JSON Schema | 同上 |
| `idempotency` | `command` 必填 | enum | `key`（调用方提供键，目录去重）\| `none`（目标系统不支持，引擎强制 `max_attempts=1`） |
| `compensate` | 否 | object | `{ capability: name@version, input_map: {...} }`；缺省即不可逆 |
| `risk` | 是 | enum | `low` \| `medium` \| `high`。`command` 且无 `compensate` 时不得低于 `medium` |
| `requires_approval` | 否 | bool | 默认 `false`；`command` 无 `compensate` 时必须为 `true`，且 `risk` 至少为 `medium`（AGENTS.md 第 5 条、规则 CAP-007） |
| `retry` | 否 | object | `{ retryable_errors: [...], max_attempts, backoff }`；缺省按 §4 的错误分类 |
| `rate_limit` | 否 | object | `{ per_tenant_rps, per_run_calls }` |
| `data_class_out` | 是 | enum | 输出的最高密级：`public` \| `internal` \| `confidential` \| `restricted` |
| `timeout_max` | 是 | duration | 调用方 `timeout` 不得超过它 |
| `provider` | 是 | object | `{ type: connector|plugin|builtin, ref: string }` |
| `auth` | 否 | object | `{ secret_ref: string }`，只存引用，不存明文 |

**没有**为"将来也许"预留的字段（A5.4）。

### 2.1 补偿输入映射

`compensate.input_map` 的键是补偿 Capability 输入对象的字段名；值必须是 JSON 字符串，内容为 RFC 6901 JSON Pointer，指向原 Capability 成功结果 `broker.Result.Output` 中的值。空指针表示整个结果文档。映射只复制现存 JSON 值，不支持表达式、模板、网络查询或从原始调用输入取值。缺少目标必填字段、指针格式非法或指向不存在的值时，补偿拒绝执行。目标输入最终仍由补偿 Capability 自己的 `input_schema` 校验。

示例：`{"contract_id":"/contract_id","previous_status":"/previous_status"}` 表示将 Provider 成功结果中的两个字段映射到补偿能力输入。Provider 必须在输出 Schema 中声明这些字段，才能通过 Broker 的输出校验并供补偿使用。

## 3. Manifest 的 JSON Schema（节选，完整文件落 `schemas/capability.schema.json`）

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://lantai.local/schemas/capability.schema.json",
  "type": "object",
  "additionalProperties": false,
  "required": ["name", "version", "kind", "summary", "risk", "data_class_out", "timeout_max", "provider"],
  "properties": {
    "name": { "type": "string", "pattern": "^[a-z][a-z0-9]*(\\.[a-z][a-z0-9_]*){1,3}$" },
    "version": { "type": "integer", "minimum": 1 },
    "kind": { "enum": ["invoke", "event"] },
    "summary": { "type": "string", "maxLength": 120 },
    "side_effect": { "enum": ["none", "query", "command"] },
    "idempotency": { "enum": ["key", "none"] },
    "risk": { "enum": ["low", "medium", "high"] },
    "requires_approval": { "type": "boolean", "default": false },
    "data_class_out": { "enum": ["public", "internal", "confidential", "restricted"] },
    "timeout_max": { "type": "string", "pattern": "^[0-9]+(ms|s|m|h|d)$" },
    "input_schema": { "type": "object" },
    "output_schema": { "type": "object" },
    "compensate": {
      "type": "object",
      "additionalProperties": false,
      "required": ["capability"],
      "properties": {
        "capability": { "type": "string", "pattern": "^[a-z][a-z0-9_.]*@[0-9]+$" },
        "input_map": { "type": "object" }
      }
    },
    "provider": {
      "type": "object",
      "additionalProperties": false,
      "required": ["type", "ref"],
      "properties": {
        "type": { "enum": ["connector", "plugin", "builtin"] },
        "ref": { "type": "string" }
      }
    }
  },
  "allOf": [
    { "if": { "properties": { "kind": { "const": "invoke" } } },
      "then": { "required": ["side_effect", "input_schema", "output_schema"] } },
    { "if": { "properties": { "side_effect": { "const": "command" } }, "required": ["side_effect"] },
      "then": { "required": ["idempotency"] } }
  ]
}
```

## 4. 错误分类与重试（Broker 与引擎共用）

| `error_class` | 含义 | 引擎行为 |
|---|---|---|
| `retryable` | 超时、5xx、限流、连接失败 | 按节点 `retry` 重试；`idempotency: none` 的 command 不重试 |
| `fatal` | 输入校验失败、4xx 业务错误、Schema 不符 | 不重试，走 `on_failure` 或 Run 失败 |
| `policy_denied` | 策略、权限、预算拒绝 | 不重试，**不能**被 `on_failure` 吞掉后继续写操作；进入 `Failed` 并写审计 |
| `outcome_unknown` | command 已发出但没拿到结果（超时） | 有 `idempotency: key`：用同一键重试；`none`：Run 进入 `Waiting` 并创建人工任务确认 |

`outcome_unknown` 是新增分类（C4 `node_executions.error_class` 的 CHECK 需同步，见 §9）。

## 5. Broker 调用序列（C15 §5.3 的展开）

`Invoke` 必须按此顺序执行，任一步失败即停止并写审计：

1. `execctx.FromContext`，不完整则 `ErrIncompleteContext`，fail-closed。
2. 解析 `capRef`，取 manifest；不存在返回 `fatal`。
3. **鉴权**（拒绝优先）：策略版本取 `ExecContext.PolicyVer`，**不读最新策略**。
4. **预算**：扣 `Budget` 的调用次数与时间；不足返回 `policy_denied`。
5. **输入 Schema 校验**：失败返回 `fatal`。
6. **限流**：`rate_limit`。
7. **幂等**：`command` 且 `idempotency=key`：对 `wf.capability_invocations (tenant_id, capability, idempotency_key)` 插入 `in_flight`。已存在且 `succeeded` 则直接返回原结果；已存在且 `in_flight` 且未超时则返回 `retryable`（调用方稍后重试）。
8. 调用 provider（经 Plugin Host 或内置连接器）。
9. **输出 Schema 校验**：失败返回 `fatal`，**不**把未校验的输出交给下游。
10. 更新幂等表为 `succeeded/failed`，写审计，返回 `Result.AuditRef`。

`idempotency=none` 的 command：步骤 7 跳过，Broker 在步骤 4 把 `max_attempts` 收紧为 1。

## 6. 校验规则（`make capability-lint`，注册时与 CI 同时执行）

| 编码 | 级别 | 规则 |
|---|---|---|
| CAP-001 | E | Manifest 不符合 §3 的 Schema |
| CAP-002 | E | `command` 没有 `idempotency` |
| CAP-003 | E | `compensate.capability` 不存在，或自身 `side_effect` 不是 `command` |
| CAP-004 | E | 补偿链成环（A 的补偿是 B，B 的补偿是 A） |
| CAP-005 | E | `input_schema` / `output_schema` 缺 `additionalProperties: false` |
| CAP-006 | E | `kind=event` 带了 `side_effect` 或 `compensate` |
| CAP-007 | E | `command` 无 `compensate` 时，`risk` 低于 `medium` 或 `requires_approval=false` |
| CAP-008 | E | `auth.secret_ref` 指向不存在的密钥引用，或 manifest 内出现疑似明文密钥 |
| CAP-009 | W | `command` 无 `compensate`（不可逆），发布流程需提示 |
| CAP-010 | W | `timeout_max` > 5m（起始值，估算） |

## 7. 场景 A 的四个能力（已读到的部分）

| 能力 | side_effect | idempotency | compensate | risk | 备注 |
|---|---|---|---|---|---|
| `doc.parse@1` | query | — | — | low | HTTP 连接器 |
| `kb.search@1` | query | — | — | low | 只读，可给 Agent 白名单 |
| `contract.update_status@2` | command | key | `contract.revert_status@2` | medium | 键由流程提供，格式 `${run.id}:${node.id}` |
| `contract.update_status@3` | command | key | `contract.revert_status@2` | medium | 追加版本；输出声明 `contract_id`、`previous_status` 供补偿映射 |
| `contract.revert_status@2` | command | key | 无 | medium | 补偿本身也要幂等；其补偿失败进入 `CompensationFailed` |

---

# 第二部分　C7 插件协议规范

## 1. 范围

Go 内核与插件（连接器、Code Node、渠道适配器）的**唯一**通信协议（D2、C15 §5.4）。传输：同机 Unix domain socket 上的 gRPC；远程服务形态的插件走 mTLS gRPC，方法集相同。

**协议只有三个方法**。新增能力通过 `Invoke` 的 `kind` 与 `method` 表达，不新增 RPC（A5.4、J8）。

## 2. `proto/plugin/v1/plugin.proto`

```proto
syntax = "proto3";
package lantai.plugin.v1;
option go_package = "github.com/kalandramo/lantai/internal/plugin/protocol/pluginv1";

service Plugin {
  rpc Invoke(InvokeRequest) returns (InvokeResponse);
  rpc Health(HealthRequest) returns (HealthStatus);
  rpc Drain(DrainRequest) returns (DrainResponse);
}

// ExecContext 的传输形态。缺任何一个 required 语义字段，宿主必须拒绝（fail-closed）。
message ExecContextWire {
  string tenant_id = 1;
  string workspace_id = 2;
  string principal_id = 3;
  string principal_kind = 4;      // user | service | trigger
  string run_id = 5;
  string node_id = 6;
  int32  attempt = 7;
  string trace_id = 8;
  string policy_ver = 9;
  string data_class = 10;         // public | internal | confidential | restricted
  int64  deadline_unix_ms = 11;
  BudgetWire budget = 12;
}

message BudgetWire {
  int64 remaining_tokens = 1;
  int64 remaining_cost_micro_cny = 2;   // 微元，避免浮点
  int32 remaining_calls = 3;
  int64 remaining_ms = 4;
}

message InvokeRequest {
  ExecContextWire ctx = 1;
  string kind = 2;                // capability | code_node | channel_send | channel_parse
  string target = 3;              // capability 的 name@version，或 code 的 entry
  bytes  input_json = 4;          // UTF-8 JSON，大小上限见 §4
  string idempotency_key = 5;     // 空字符串表示该调用声明 idempotency:none
}

message InvokeResponse {
  oneof outcome {
    bytes output_json = 1;
    PluginError error = 2;
  }
  int64 duration_ms = 3;
  map<string, int64> usage = 4;   // egress_bytes, cpu_ms, mem_peak_kb 等，由宿主计量
}

message PluginError {
  ErrorClass class = 1;
  string code = 2;                // 插件自定义的稳定错误码，≤ 64 字符
  string message = 3;             // 不得包含密钥或完整输入；宿主会做脱敏扫描
}

enum ErrorClass {
  ERROR_CLASS_UNSPECIFIED = 0;    // 宿主一律按 fatal 处理
  RETRYABLE = 1;
  FATAL = 2;
  POLICY_DENIED = 3;
  OUTCOME_UNKNOWN = 4;
}

message HealthRequest {}
message HealthStatus {
  enum State { STATE_UNSPECIFIED = 0; STARTING = 1; READY = 2; DRAINING = 3; UNHEALTHY = 4; }
  State state = 1;
  int32 inflight = 2;
  string version = 3;             // 插件包版本
}

message DrainRequest { int64 deadline_unix_ms = 1; }
message DrainResponse { int32 inflight_remaining = 1; }
```

## 3. 生命周期与排空

| 状态 | 进入条件 | 宿主行为 |
|---|---|---|
| `STARTING` | 进程拉起 | 不路由流量，等待 `Health=READY`，超时（起始值 30s，估算）判启动失败 |
| `READY` | 就绪 | 接受 `Invoke` |
| `DRAINING` | 收到 `Drain` | 拒绝**新**调用（返回 `RETRYABLE` + code `draining`），等待在途调用完成或到截止时间 |
| `UNHEALTHY` | 连续 3 次 Health 失败（起始值） | Plugin Host Manager 摘除并拉起替代实例 |

**版本热切换**（架构结论 3）：新版本实例 `READY` 后，Manager 切换路由，再对旧实例调用 `Drain`，排空完成或超时后销毁。**所有注册必须可撤销**：实例销毁时，它登记的 Capability 路由一并摘除。

## 4. 限制（起始值，估算，P0.6/P0.7 实测后经 L2 调整）

| 项 | 值 |
|---|---|
| `input_json` 与 `output_json` 单个上限 | 1 MiB；更大对象走对象存储，传 URI |
| 单实例并发 | 由 manifest 声明，默认 10 |
| 单次调用截止 | 取 `ctx.deadline_unix_ms` 与 manifest `timeout_max` 的较小值 |
| 宿主对插件进程 | 默认 `NetworkPolicy=DenyAll`；出站只经 Egress Proxy（F9） |

## 5. 插件侧义务与宿主侧义务

- 插件**不得**自行持久化 `ExecContext` 或把它写入日志（C15 §7.3 评审项）。
- 宿主在每次 `Invoke` 前校验 `ctx.tenant_id` 与实例所属租户一致，**不一致直接拒绝并写审计**。T2 沙箱的实例以租户为隔离边界，不跨租户复用。
- 宿主对 `PluginError.message` 做密钥模式扫描，命中则替换并告警。

## 6. 协议测试

- `buf breaking` 对 `main` 比对，任何字段删除、编号复用都失败（F13）。
- 契约测试夹具：一个"回声插件"，覆盖正常、四类错误、超时、Drain 中新调用被拒、租户不匹配被拒。放 `internal/plugin/protocol/testdata/`。

---

# 第三部分　C8 渠道网关规范

## 1. 职责（D9）

渠道网关只做：**验签、去重、3 秒内 ACK、标准化、身份映射**。不做：意图识别、业务判断、调 Agent。收到合法新事件后，向 `workflow-engine` 发 Trigger，由引擎创建 Run。

## 2. 标准事件模型 `proto/events/v1/channel.proto`

```proto
syntax = "proto3";
package lantai.events.v1;
option go_package = "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1";

message ChannelEvent {
  string event_id = 1;            // 平台生成 UUIDv7
  string channel = 2;             // P1 只允许 "feishu"
  string external_event_id = 3;   // 渠道原始事件 ID，用于去重
  string tenant_id = 4;
  string workspace_id = 5;
  int64  occurred_at_unix_ms = 6; // 渠道事件时间；解释器的"当前时间"来自这里
  Sender sender = 7;
  oneof body {
    Message message = 10;
    CardAction card_action = 11;
  }
}

message Sender {
  string external_user_id = 1;    // 渠道侧用户标识
  string principal_id = 2;        // 映射后的平台 Principal；未映射为空
  bool   mapped = 3;
}

message Message {
  string conversation_id = 1;     // 渠道会话 ID（私聊或群）
  string conversation_kind = 2;   // direct | group
  string message_id = 3;
  string text = 4;
  bool   mentions_bot = 5;
  bool   has_file = 6;
  repeated FileRef files = 7;
}

message FileRef {
  string file_id = 1;             // 平台侧对象存储引用，不是渠道 key
  string name = 2;
  int64  size_bytes = 3;
  string mime = 4;
}

message CardAction {
  string message_id = 1;          // 被点击的卡片所属消息
  string action_key = 2;          // 卡片按钮声明的 key
  bytes  value_json = 3;
  string signal_name = 4;         // 网关在发卡片时写入，回调时据此投递 Signal
  string signal_dedup_key = 5;
  string run_id = 6;
  bytes  action_token = 7;         // 一次性签名凭证；旧卡片缺失时拒绝
}
```

CEL 的 `trigger.message.has_file`、`mentions_bot`、`files[0]` 与上表字段一一对应。**`trigger.principal` 来自 `Sender.principal_id`，不是渠道自报的用户名**（C4 `human_tasks.decided_by` 同理）。

## 3. 入站处理流程

上表步骤 1–4 与 9 描述部署环境的 Webhook 传输。A5 P0-CR-26 另批准本地开发可使用飞书官方 SDK 长连接：建连由应用主动发起，SDK完成连接鉴权后将事件交给相同的步骤 5–8；长连接没有 HTTP challenge/ACK，也不支持回调订阅。事件处理器应在 3 秒内完成持久接收，随后由 outbox 异步派发。两种传输不得各自实现去重、标准化或触发语义。

| 步 | 动作 | 失败处理 |
|---|---|---|
| 1 | 读取原始 body（不改动）、头部 | 已核对（官方事件订阅文档） |
| 2 | **验签**（渠道适配器实现，见 §4） | 已核对（event_id 重试需幂等处理） |
| 3 | 解密（若启用加密） | 已核对（订阅事件 v2 schema） |
| 4 | **URL 验证握手**请求：直接按渠道要求回应 | 已核对；URL 验证请求不走事件签名校验 |
| 5 | **去重**：`INSERT INTO ch.inbound_events (tenant_id, channel, external_event_id) ON CONFLICT DO NOTHING`，未插入则视为重复，**直接 ACK 不重复触发** | 已核对并修正明文 framing 处理 |
| 6 | 标准化为 `ChannelEvent` | 已核对；按 URL 验证约定直接响应 challenge |
| 7 | 文件类附件**异步**下载到对象存储，事件先 ACK | 已核对事件类型与核心字段；完整 mention 映射待联调 |
| 8 | 向引擎发 Trigger（在写入 `ch.inbound_events` 的同一事务写 outbox） | 引擎不可用：outbox 重发 |
| 9 | 返回渠道要求的 ACK | — |

**第 5 步与第 8 步共用同一事务**，保证"去重记录存在则 Trigger 一定会被投递"。ACK 目标：P99 < 500ms（A1.3.1，待压测校准）；渠道侧硬限制见 §4。

## 4. 飞书适配器

### 4.1 事实核对表（部分已核对）

本表参数已逐项对照飞书开放平台官方事件订阅文档核查；已确认项的状态记在末列。文件资源下载、卡片动作回调细节及身份标识仍需在测试应用联调前补核，发现差异按 L1 修正。

| # | 项 | 我的理解 | 状态 |
|---|---|---|---|
| 1 | 事件订阅响应时限 | 需在约 3 秒内返回 HTTP 200，否则判失败并重试 | 已核对（官方事件订阅文档） |
| 2 | 重试 | 失败时按递增间隔重试若干次，事件携带相同 `event_id` | 已核对（event_id 重试需幂等处理） |
| 3 | 事件格式 | v2.0：`header.event_id / event_type / token / tenant_key / app_id`，`event` 为载荷 | 已核对（订阅事件 v2 schema） |
| 4 | 签名 | 头 `X-Lark-Request-Timestamp`、`X-Lark-Request-Nonce`、`X-Lark-Signature`；签名为 SHA256(timestamp + nonce + Encrypt Key + body) 的十六进制 | 已核对；URL 验证请求不走事件签名校验 |
| 5 | 加密 | 配置 Encrypt Key 后 body 为 encrypt envelope；AES-CBC，AES 密钥为 Encrypt Key 的 SHA256；解密明文含前缀，需提取 JSON 消息 | 已核对并修正明文 framing 处理 |
| 6 | 握手 | 配置回调地址时发送 `challenge`，需原样返回 | 已核对；按 URL 验证约定直接响应 challenge |
| 7 | 收消息事件 | `im.message.receive_v1`；`message.chat_type` 区分单聊与群；`message.mentions[]` 含被 @ 对象 | 已核对事件类型与核心字段；完整 mention 映射待联调 |
| 8 | 文件消息 | `message_type=file`，content 含 `file_key`；需用消息资源接口下载 | 待核对 |
| 9 | 卡片回调 | `card.action.trigger`，同样有响应时限 | 待核对 |
| 10 | 用户标识 | `open_id`（应用内）、`union_id`（开发者内）、`user_id`（租户内，需权限） | 待核对 |

### 4.2 飞书到标准模型的映射（依 §4.1 成立为前提）

| 标准字段 | 飞书来源 |
|---|---|
| `external_event_id` | `header.event_id` |
| `occurred_at_unix_ms` | `header.create_time` |
| `sender.external_user_id` | `event.sender.sender_id.open_id` |
| `message.conversation_id` | `event.message.chat_id` |
| `message.conversation_kind` | `chat_type`：`p2p`→`direct`，`group`→`group` |
| `message.mentions_bot` | `mentions[]` 中存在 bot 自身（按应用 `open_id` 比对） |
| `message.has_file` / `files` | `message_type=file` 且下载成功 |

### 4.3 身份映射（`ch.identity_bindings`）

- 渠道用户 → 平台 Principal 的绑定由租户管理员或 SSO 流程建立（SCIM 在 P2）。
- **未绑定用户**：`Sender.mapped=false`。流程是否允许未绑定用户触发，由触发器 `when` 或策略决定；**默认拒绝**，网关回复"未授权"提示卡片，不创建 Run。
- 审批类人工任务的 `decided_by` 必须是已映射的 Principal；未映射的卡片点击视为无效，不投递 Signal。

卡片回调携带由 Lantai 签发的 `action_token`。令牌绑定 tenant/workspace、Run、human task、当前受理 Principal、action key、Signal 去重身份、决策和有效期。workflow-engine 消费前重新核验任务状态与当前受理人；只接受一个动作，token 哈希、Signal 和渠道 receipt 在事务内原子写入。信号 worker 使用现有 `task.completed` 转换推进人工任务，C10 持久事件仍为 `human_task.completed`。按钮动作的 `value_json` 当前限空对象；表单字段开放前必须接入表单 Schema 校验。详细决议见 P0-CR-28。

## 5. "伪渠道"契约测试（对应风险 R12）

在 `internal/channel/gateway/testdata/fake_channel/` 放一个不是飞书的渠道夹具：不同的事件 ID 字段名、没有 `mentions`、文件以 URL 而不是 key 给出。网关内核测试用它跑完整 §3 流程，**内核代码里出现 `feishu` 字样即测试失败**（仅 `internal/channel/feishu` 可含）。这样"首批只做飞书"不会把抽象绑死，也不用预留任何字段。

## 6. 限流与保护

| 项 | 起始值（估算） | 行为 |
|---|---|---|
| 每租户入站事件速率 | 200 事件/秒 | 超出返回渠道允许的限流响应并告警 |
| 单事件 body 上限 | 1 MiB | 超出拒绝 |
| 签名失败率告警 | 5 分钟内 > 20 次 | 告警给安全 |

---

# 第四部分　C9 对外 API 规范

## 1. 通用约定

| 项 | 约定 |
|---|---|
| 协议 | REST + JSON，路径前缀 `/v1`；内部服务间用 Connect/gRPC，不对外 |
| 认证 | `Authorization: Bearer <token>`；Token 由控制面签发，携带 `tenant_id`、`workspace_id`、`principal`。**API 不接受请求体或查询参数里的 `tenant_id`**，租户只来自 Token |
| 幂等 | 所有 `POST` 接受 `Idempotency-Key` 头；同键同体返回首次结果，同键异体返回 409 |
| 分页 | 游标式：`?page_size=50&page_token=...`，`page_size` 上限 200；返回 `next_page_token` |
| 时间 | RFC 3339 UTC |
| 版本演进 | 只加不改；删除或语义变化走 L3，并提升路径版本 |
| 错误模型 | 统一，见 §2 |

## 2. 错误模型

```json
{
  "error": {
    "code": "FLOW_VALIDATION_FAILED",
    "class": "fatal",
    "message": "发布失败：2 项静态检查错误",
    "trace_id": "0af7651916cd43dd8448eb211c80319c",
    "details": [
      { "rule": "E007", "path": "nodes[3]", "message": "非终止节点缺少显式 next" }
    ]
  }
}
```

| HTTP | `class` | 典型 `code` |
|---|---|---|
| 400 | fatal | `INVALID_ARGUMENT`、`FLOW_VALIDATION_FAILED` |
| 401 | policy_denied | `UNAUTHENTICATED` |
| 403 | policy_denied | `PERMISSION_DENIED`、`BUDGET_EXCEEDED` |
| 404 | fatal | `NOT_FOUND`（**跨租户资源一律 404，不返回 403，避免泄露存在性**） |
| 409 | fatal | `IDEMPOTENCY_CONFLICT`、`VERSION_CONFLICT` |
| 429 | retryable | `RATE_LIMITED`，带 `Retry-After` |
| 503 | retryable | `UNAVAILABLE` |

## 3. OpenAPI（核心路径，完整文件落 `proto/api/v1/openapi.yaml`）

```yaml
openapi: 3.1.0
info: { title: Lantai API, version: 1.0.0 }
servers: [{ url: /v1 }]
security: [{ bearer: [] }]
components:
  securitySchemes:
    bearer: { type: http, scheme: bearer }
  parameters:
    IdempotencyKey: { name: Idempotency-Key, in: header, required: false, schema: { type: string, maxLength: 128 } }
    PageSize:  { name: page_size,  in: query, schema: { type: integer, minimum: 1, maximum: 200, default: 50 } }
    PageToken: { name: page_token, in: query, schema: { type: string } }
  schemas:
    Error:
      type: object
      required: [error]
      properties:
        error:
          type: object
          required: [code, class, message, trace_id]
          properties:
            code: { type: string }
            class: { enum: [retryable, fatal, policy_denied] }
            message: { type: string }
            trace_id: { type: string }
            details: { type: array, items: { type: object } }
    Run:
      type: object
      required: [run_id, flow_id, flow_version, state, created_at]
      properties:
        run_id: { type: string, format: uuid }
        flow_id: { type: string, format: uuid }
        flow_version: { type: integer }
        state: { enum: [Pending, Running, Waiting, Succeeded, Failed, TimedOut, Cancelling, Cancelled, Compensating, Compensated, CompensationFailed] }
        created_at: { type: string, format: date-time }
paths:
  /flows:
    get:  { summary: 列出流程, parameters: [{ $ref: '#/components/parameters/PageSize' }, { $ref: '#/components/parameters/PageToken' }], responses: { '200': { description: ok } } }
    post: { summary: 创建流程草稿, parameters: [{ $ref: '#/components/parameters/IdempotencyKey' }], responses: { '201': { description: created }, '400': { description: 校验失败 } } }
  /flows/{flow_id}/versions:
    post: { summary: 发布新版本（只追加，触发 C5 静态检查）, responses: { '201': { description: created }, '400': { description: E/W 规则结果 } } }
  /runs:
    get:  { summary: 列出 Run, responses: { '200': { description: ok } } }
    post: { summary: 手动触发（manual trigger）, parameters: [{ $ref: '#/components/parameters/IdempotencyKey' }], responses: { '202': { description: accepted } } }
  /runs/{run_id}:
    get: { summary: Run 详情, responses: { '200': { description: ok }, '404': { description: 不存在或跨租户 } } }
  /runs/{run_id}/events:
    get: { summary: Run 事件时间线（run_events，分页）, responses: { '200': { description: ok } } }
  /runs/{run_id}:cancel:
    post: { summary: 取消, responses: { '202': { description: accepted } } }
  /human-tasks/{human_task_id}:complete:
    post: { summary: 提交人工任务结果（决策人取自 Token，不取自请求体）, responses: { '200': { description: ok }, '409': { description: 已处理 } } }
  /signals:
    post: { summary: 向等待中的 Run 发送信号（需 dedup_key）, responses: { '202': { description: accepted } } }
  /capabilities:
    get: { summary: 能力目录, responses: { '200': { description: ok } } }
  /audit/events:export:
    post: { summary: 导出审计包（含哈希链校验清单）, responses: { '202': { description: accepted } } }
  /hooks/{trigger_id}:
    post: { summary: Webhook 触发入口（独立签名方案，不用 Bearer）, security: [], responses: { '202': { description: accepted } } }
```

渠道回调入口 `/channels/feishu/events` **不在对外 API 里**，它由 `channel-gateway` 单独暴露，签名按 C8。

## 4. API 与 C15 的关系

- `api-gateway` 不含业务逻辑，只做认证、限流、路由（C15 §2）。`FLOW_VALIDATION_FAILED` 的规则判定在 `internal/workflow/dsl`，网关只透传。
- 所有从 Token 取得的租户信息经 `execctx.Inject` 写入 context，下游不再接受租户参数（C15 §5.1 规则）。

---

# 第五部分　C10 事件与日志 Schema 规范

## 1. 四类日志（D10）

| 类别 | 存储 | 语义 | 默认保留（起始值，需你按合规确认） | 链 |
|---|---|---|---|---|
| 交互日志 | `ch.inbound_events` + 对象存储 | 渠道原始事件与回复 | 90 天 | 无 |
| Agent 日志 | 对象存储 + `wf.run_events`（引用） | 模型输入输出、工具调用、预算 | 180 天；高密级数据按策略缩短 | 随 Run |
| 工作流日志 | `wf.run_events` | 状态迁移、任务、定时器、人工任务 | 365 天 | 每 Run 一条链 |
| 审计日志 | `aud.audit_events` | 谁、何时、对什么做了什么、结果 | 按等保要求，**≥ 6 个月**，建议 1 至 3 年 | 每租户一条链 |

注：等保对审计日志保存期的具体要求请安全负责人核对，本表数字不是合规结论。

## 2. 事件 Envelope（所有事件共用）

```proto
syntax = "proto3";
package lantai.events.v1;
option go_package = "github.com/kalandramo/lantai/internal/audit/eventsv1";

message Envelope {
  string event_id = 1;             // UUIDv7
  string type = 2;                 // 见 §3 目录，形如 "run.state_changed"
  int32  schema_version = 3;       // 该 type 的 Schema 版本，≥ 1
  string tenant_id = 4;
  string workspace_id = 5;
  string run_id = 6;               // 可空（如纯控制面事件）
  string node_id = 7;              // 可空
  string trace_id = 8;
  string principal_id = 9;
  int64  occurred_at_unix_ms = 10;
  string data_class = 11;
  bytes  payload_json = 12;        // 与 type+schema_version 对应的 JSON Schema 校验通过
}
```

## 3. 事件类型目录（P0/P1 必须有的）

| `type` | 写入表 | 关键 payload 字段 |
|---|---|---|
| `run.created` | `run_events` | `flow_id, flow_version, trigger_id, principal` |
| `run.state_changed` | `run_events` | `from, to, reason` |
| `node.scheduled` / `node.started` / `node.succeeded` / `node.failed` / `node.retrying` / `node.skipped` | `run_events` | `node_id, iteration_key, attempt, error_class?` |
| `capability.invoked` | `run_events` + `audit_events` | `capability, side_effect, idempotency_key?, audit_ref, outcome` |
| `agent.step` | `run_events`（引用对象存储） | `step, model, tokens_in, tokens_out, cost_micro_cny, tool_calls[], blob_ref` |
| `human_task.created` / `human_task.completed` / `human_task.escalated` / `human_task.timed_out` | `run_events` + `audit_events` | `human_task_id, assignee, decided_by?, decision?` |
| `timer.fired` / `signal.received` | `run_events` | `kind` / `name, dedup_key` |
| `compensation.requested` / `compensation.failed` | `run_events` + `audit_events` | `node_ids[], reason`；**`compensation.failed` 触发告警** |
| `policy.denied` | `audit_events` | `subject, action, resource, policy_ver, rule` |
| `secret.accessed` | `audit_events` | `secret_ref, purpose`（**不含值**） |
| `flow.published` | `audit_events` | `flow_id, version, content_hash, validation_warnings[]` |
| `auth.login` / `auth.token_issued` | `audit_events` | `principal_id, method` |

每个 `type` 对应 `schemas/events/<type>.v<N>.schema.json`，CI 校验 payload 与 Schema 一致。
持久化到 `wf.run_events` 的新事件 payload 必须携带 `schema_version` 并遵守本目录；表级 `schema_version` 列标记解码版本，既有行新增列默认值为 0，旧 payload 若碰巧含同名业务字段仍按旧格式读取。迁移不得改写历史 payload、类型或哈希，回放器按列版本选择解码器。

## 4. 哈希链

### 4.1 工作流链（`wf.run_events`）

`hash = SHA256(prev_hash || canonical_json({type, payload, seq, created_at}))`。首事件的 `prev_hash` 为 32 字节零值。`canonical_json` 采用 RFC 8785（JCS）规范化，保证不同语言实现得到同一字节序列。验证程序放 `internal/audit/verify`，对一个 Run 从 `seq=1` 重放比对。

### 4.2 审计链（`aud.audit_events`，CR-06）

- 每租户一条链。写入时在**同一事务**内：锁 `aud.chain_heads` 该租户行（`FOR UPDATE`）→ 读 `last_seq`、`last_hash` → 计算新 `hash` → 插入事件 → 更新 `chain_heads`。
- 代价：同一租户的审计写入被串行化。**这是风险**：高并发租户下可能成为瓶颈。缓解：批量写（一个事务写多条，一次推进链头）；P0.5 压测中量化，起始阈值为单租户 1000 审计事件/秒（**估算**），不达标则改为按 `(tenant, shard)` 分链并在 §4.3 增加"分片头汇总哈希"。
- 链头定期（起始值每小时，估算）生成**检查点**，写入对象存储并可选外部时间戳或签名，防止整链被重写。

### 4.3 验证与导出

导出审计包含：事件文件、每条的 `prev_hash/hash`、检查点清单。`POST /audit/events:export` 的结果附一个校验脚本说明，第三方可在不接触平台的情况下验证链连续。

## 5. 演进规则

1. 只加不改：新增可选字段 = 同 `schema_version` 兼容；改变字段含义或删字段 = 新 `schema_version`，**旧版本事件永不重写**。
2. `type` 一旦发布不得复用语义。
3. 消费者必须忽略未知字段，但**生产者不得写入 Schema 之外的字段**（校验失败拒绝写入）。
4. 密钥、完整模型上下文不得进 `payload`；高密级内容只放对象存储引用，且引用本身记录 `data_class`。

---

# 第六部分　控制面、审计面、渠道面字段级 DDL

约定同 C4 §1：UUIDv7 主键、`tenant_id uuid NOT NULL`、`timestamptz`、迁移文件只加不改。

## 1. 控制面 `cp`

```sql
CREATE SCHEMA IF NOT EXISTS cp;

CREATE TABLE cp.tenants (
  tenant_id   uuid PRIMARY KEY,
  name        text NOT NULL,
  status      text NOT NULL DEFAULT 'active',
  timezone    text NOT NULL DEFAULT 'Asia/Shanghai',  -- cron 触发器按租户时区
  created_at  timestamptz NOT NULL,
  CONSTRAINT ck_tenants_status CHECK (status IN ('active','suspended','deleted'))
);

CREATE TABLE cp.workspaces (
  tenant_id     uuid NOT NULL,
  workspace_id  uuid PRIMARY KEY,
  name          text NOT NULL,
  created_at    timestamptz NOT NULL,
  CONSTRAINT uq_workspaces_name UNIQUE (tenant_id, name)
);

CREATE TABLE cp.members (
  tenant_id    uuid NOT NULL,
  principal_id uuid NOT NULL,
  workspace_id uuid NOT NULL,
  role         text NOT NULL,      -- 如 admin|builder|legal_reviewer；角色名由租户定义
  created_at   timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, principal_id, workspace_id, role)
);

CREATE TABLE cp.flows (
  tenant_id     uuid NOT NULL,
  flow_id       uuid PRIMARY KEY,
  workspace_id  uuid NOT NULL,
  name          text NOT NULL,
  created_at    timestamptz NOT NULL,
  CONSTRAINT uq_flows_name UNIQUE (tenant_id, workspace_id, name)
);

CREATE TABLE cp.flow_versions (                   -- 只允许 INSERT（F15）
  tenant_id     uuid NOT NULL,
  flow_id       uuid NOT NULL,
  version       bigint NOT NULL,
  definition    jsonb NOT NULL,
  content_hash  bytea NOT NULL,                   -- sha256(JCS(definition))
  published_by  uuid NOT NULL,
  published_at  timestamptz NOT NULL,
  warnings      jsonb NOT NULL DEFAULT '[]'::jsonb,   -- 发布时 W 规则结果
  PRIMARY KEY (flow_id, version)
);

CREATE TABLE cp.agent_defs (
  tenant_id    uuid NOT NULL,
  agent_id     uuid PRIMARY KEY,
  workspace_id uuid NOT NULL,
  name         text NOT NULL,
  created_at   timestamptz NOT NULL,
  CONSTRAINT uq_agent_defs_name UNIQUE (tenant_id, workspace_id, name)
);

CREATE TABLE cp.agent_versions (                  -- 只允许 INSERT
  tenant_id    uuid NOT NULL,
  agent_id     uuid NOT NULL,
  version      bigint NOT NULL,
  definition   jsonb NOT NULL,        -- 目标、提示词、模型策略、能力白名单（默认空）、预算、output_schema 引用
  content_hash bytea NOT NULL,
  published_at timestamptz NOT NULL,
  PRIMARY KEY (agent_id, version)
);

CREATE TABLE cp.apps (
  tenant_id    uuid NOT NULL,
  app_id       uuid PRIMARY KEY,
  workspace_id uuid NOT NULL,
  name         text NOT NULL,
  created_at   timestamptz NOT NULL,
  CONSTRAINT uq_apps_name UNIQUE (tenant_id, workspace_id, name)
);

CREATE TABLE cp.triggers (
  tenant_id     uuid NOT NULL,
  trigger_id    uuid PRIMARY KEY,
  app_id        uuid NOT NULL,
  type          text NOT NULL,
  flow_id       uuid NOT NULL,
  flow_version  bigint NOT NULL,                  -- 引用固定版本
  canary_flow_version bigint,                     -- 灰度（P2）
  canary_percent int,
  config        jsonb NOT NULL,
  enabled       boolean NOT NULL DEFAULT false,
  CONSTRAINT ck_triggers_type CHECK (type IN
    ('channel.message','webhook','schedule','event','manual','subflow')),
  CONSTRAINT ck_triggers_canary CHECK (canary_percent IS NULL OR (canary_percent BETWEEN 1 AND 99))
);

CREATE TABLE cp.capabilities (
  name            text NOT NULL,
  version         int  NOT NULL,
  tenant_id       uuid,                           -- NULL 表示平台内置，非 NULL 表示租户自有
  kind            text NOT NULL,
  manifest        jsonb NOT NULL,
  content_hash    bytea NOT NULL,
  registered_at   timestamptz NOT NULL,
  PRIMARY KEY (name, version),
  CONSTRAINT ck_cap_kind CHECK (kind IN ('invoke','event'))
);
-- 租户自有能力的 name 必须带租户前缀，避免与内置冲突；由注册 API 校验（规则 CAP-001 之外的应用层规则）。

CREATE TABLE cp.connectors (
  tenant_id     uuid NOT NULL,
  connector_id  uuid PRIMARY KEY,
  workspace_id  uuid NOT NULL,
  type          text NOT NULL,                    -- http | db | mail | file
  config        jsonb NOT NULL,                   -- 不含密钥
  secret_ref    text,
  created_at    timestamptz NOT NULL
);

CREATE TABLE cp.plugin_installs (
  tenant_id     uuid NOT NULL,
  install_id    uuid PRIMARY KEY,
  workspace_id  uuid NOT NULL,
  package_ref   text NOT NULL,                    -- 构建产物引用
  package_digest bytea NOT NULL,                  -- sha256
  scan_status   text NOT NULL,                    -- pending | passed | failed
  state         text NOT NULL,                    -- installed | active | draining | removed
  installed_at  timestamptz NOT NULL,
  CONSTRAINT ck_pi_scan CHECK (scan_status IN ('pending','passed','failed')),
  CONSTRAINT ck_pi_state CHECK (state IN ('installed','active','draining','removed')),
  -- 未通过扫描的包不得进入 active（F9：构建产物未经扫描不得执行）
  CONSTRAINT ck_pi_active_scanned CHECK (state <> 'active' OR scan_status = 'passed')
);

CREATE TABLE cp.secrets (                          -- 无 value 列
  tenant_id    uuid NOT NULL,
  secret_ref   text NOT NULL,
  backend      text NOT NULL,                      -- vault | kms
  backend_path text NOT NULL,
  created_at   timestamptz NOT NULL,
  rotated_at   timestamptz,
  PRIMARY KEY (tenant_id, secret_ref)
);

CREATE TABLE cp.policies (
  tenant_id   uuid NOT NULL,
  policy_id   uuid NOT NULL,
  version     bigint NOT NULL,
  document    jsonb NOT NULL,                      -- 结构由 C13 v1 定义
  created_by  uuid NOT NULL,
  created_at  timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, policy_id, version)      -- 租户隔离；版本只追加
);

`document` 结构及 `PolicyVer` 编码见 [`spec/spec/capability-policy.md`](../spec/spec/capability-policy.md)。RLS 以 tenant_id 隔离，策略版本只允许 INSERT。

CREATE TABLE cp.budgets (
  tenant_id        uuid NOT NULL,
  budget_id        uuid PRIMARY KEY,
  scope            text NOT NULL,                  -- tenant | workspace | flow
  scope_ref        uuid NOT NULL,
  period           text NOT NULL,                  -- day | month
  max_cost_micro_cny bigint NOT NULL,
  max_tokens       bigint NOT NULL,
  CONSTRAINT ck_budget_scope CHECK (scope IN ('tenant','workspace','flow')),
  CONSTRAINT ck_budget_period CHECK (period IN ('day','month'))
);
```

## 2. 审计面 `aud`

```sql
CREATE SCHEMA IF NOT EXISTS aud;

CREATE TABLE aud.chain_heads (
  tenant_id  uuid PRIMARY KEY,
  last_seq   bigint NOT NULL DEFAULT 0,
  last_hash  bytea  NOT NULL DEFAULT '\x0000000000000000000000000000000000000000000000000000000000000000'
);

CREATE TABLE aud.audit_events (
  tenant_id     uuid        NOT NULL,
  seq           bigint      NOT NULL,
  occurred_at   timestamptz NOT NULL,
  event_id      uuid        NOT NULL,
  type          text        NOT NULL,
  schema_version int        NOT NULL,
  principal_id  uuid,
  run_id        uuid,
  trace_id      text,
  data_class    text        NOT NULL,
  payload       jsonb       NOT NULL,
  prev_hash     bytea       NOT NULL,
  hash          bytea       NOT NULL,
  PRIMARY KEY (tenant_id, seq, occurred_at)        -- 分区键必须在主键内（同 ADR-15）
) PARTITION BY RANGE (occurred_at);

CREATE INDEX idx_audit_tenant_time ON aud.audit_events (tenant_id, occurred_at);
CREATE INDEX idx_audit_run ON aud.audit_events (tenant_id, run_id) WHERE run_id IS NOT NULL;
```

约束：`lantai_audit` 角色只有 `INSERT, SELECT`；没有任何服务角色拥有 `UPDATE, DELETE`；删除只经 `DROP PARTITION` 且需要独立的保留期角色加审批（E4）。

## 3. 渠道面 `ch`（CR-05）

```sql
CREATE SCHEMA IF NOT EXISTS ch;

CREATE TABLE ch.inbound_events (
  tenant_id          uuid        NOT NULL,
  channel            text        NOT NULL,
  external_event_id  text        NOT NULL,
  received_at        timestamptz NOT NULL,
  status             text        NOT NULL,         -- accepted | rejected | duplicate_ignored
  event_id           uuid,                         -- 对应标准化后的 ChannelEvent
  PRIMARY KEY (tenant_id, channel, external_event_id, received_at),
  CONSTRAINT ck_inbound_status CHECK (status IN ('accepted','rejected'))
) PARTITION BY RANGE (received_at);
```

**去重键与分区的冲突**：主键含分区键 `received_at` 后，数据库**不能**保证同一 `(tenant, channel, external_event_id)` 跨分区唯一（与 ADR-15 同类问题）。因此：

- 方案：`ch.inbound_events` **不分区**，靠定期 `DELETE` 清理老于 7 天的去重记录（去重只需覆盖渠道的重试窗口，保留 7 天是**起始值，估算**，应不短于渠道最长重试周期）；对话日志本身存对象存储，不依赖这张表。
- 因此上面的 `PARTITION BY` 在落地时去掉，主键改为 `(tenant_id, channel, external_event_id)`。**以下为落地版本：**

```sql
CREATE TABLE ch.inbound_events (
  tenant_id          uuid        NOT NULL,
  channel            text        NOT NULL,
  external_event_id  text        NOT NULL,
  received_at        timestamptz NOT NULL,
  status             text        NOT NULL,
  event_id           uuid,
  PRIMARY KEY (tenant_id, channel, external_event_id),
  CONSTRAINT ck_inbound_status CHECK (status IN ('accepted','rejected'))
);
CREATE INDEX idx_inbound_received ON ch.inbound_events (received_at);

CREATE TABLE ch.identity_bindings (
  tenant_id         uuid NOT NULL,
  channel           text NOT NULL,
  external_user_id  text NOT NULL,
  principal_id      uuid NOT NULL,
  bound_by          uuid NOT NULL,
  bound_at          timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, channel, external_user_id)
);
```

（上面"分区版"仅为说明为什么不能那样做，**请勿落地**。落地以第二段为准。）

## 4. 租户隔离与 RLS 的延伸

- `cp.*`、`ch.*`、`aud.*` 中含 `tenant_id` 的表，与 `wf.*` 一样启用 RLS，并由数据访问层在事务开头 `SET LOCAL lantai.tenant_id`（C4 §3）。
- `cp.capabilities` 是无 tenant_id 的全局平台目录，`internal/platform` Capability Catalog 可按精确 name/version 只读 manifest 与 kind；这条查询必须标注 `-- tenant-isolation: cross-tenant-by-design` 并列入 tenantcheck 的单查询白名单。租户私有能力存于 `cp.tenant_capabilities`，必须显式带 tenant_id 并受 RLS 保护。全局与租户记录同时命中同一引用时 Catalog 必须拒绝。
- `cp.tenants` 本身无 `tenant_id` 外键语义，只有平台管理员角色可读写全部，租户管理员只读自己的一行。

---

# 第七部分　联动修订

## 1. 对 C15 的修订（L1，随本包生效）

| C15 位置 | 修订 |
|---|---|
| §1 目录树，`internal/plugin/protocol` 注释 | "基于 bconf 生成"改为"基于 buf 从 `proto/plugin/v1` 生成" |
| §1 目录树 | `schemas/` 增加 `capability.schema.json`、`events/`；`proto/api/v1/openapi.yaml`；`internal/channel/gateway/testdata/fake_channel/` |
| §2 映射表 | `channel-gateway` 的存储：写 `ch.*`，不读写 `wf.*`、`cp.*` |
| §3 禁止清单 | 新增 **F16**：渠道网关内核（`internal/channel/gateway`）出现 `feishu` 字样或飞书 SDK import【阻断，AST 扫描，依据 C8 §5】 |
| §3 | 新增 **F17**：API 接受请求体或查询参数中的 `tenant_id`【阻断，OpenAPI 校验 + 代码评审，依据 C9 §1】 |
| §3 F5 | 补充：`idempotency: none` 的 command 在 Broker 中强制 `max_attempts=1`，对应测试 `TestNoIdempotencyForcesSingleAttempt` |
| §5.3 `broker.Result` / 错误 | 增加 `ErrorClass` 的四个取值（含 `outcome_unknown`），与 C6 §4、C7 `ErrorClass` 一致 |
| §7.2 | 增加 `make capability-lint`（CAP-001 至 CAP-010 子测试）、`buf breaking`、`TestInboundDedupAtomicWithOutbox`、`TestAuditChainContinuity` |
| §4 依赖矩阵 | 增加 `audit` 行：只依赖 `execctx`；任何域通过 `audit` 提供的接口写审计，不得直接写 `aud.*` 表 |

## 2. 对 C4/C5 的修订

| 位置 | 修订 |
|---|---|
| C4 §2.3 `node_executions.error_class` | CHECK 增加 `outcome_unknown`；列允许取值：`retryable, fatal, policy_denied, outcome_unknown` |
| C4 §4 控制面表清单 | 以本包第六部分的字段级 DDL 替换"关键约束"概述 |
| C5 §5.1 | `capability` 节点的 `side_effect` 与 `idempotency_key` 与 C6 §2 的 `idempotency` 取值对齐：目录为 `none` 时节点不得填 `idempotency_key`（已是 E010 反向规则） |
| C5 规则表 | 新增 E016：`channel.reply`/`channel.send` 缺 `idempotency_key`（B2 上 §8 已指出 `notify` 节点此问题，现在固化为规则） |

---

# 第八部分　B2 全包验收门禁（G1 契约冻结检查表）

| 检查项 | 命令或方法 | 通过标准 |
|---|---|---|
| SQL 可执行 | `migrate up` 在空 PG 16 上执行全部 `migrations/` | 零错误，含 `run_events`、`audit_events` 分区表 |
| sqlc 生成 | `sqlc generate` | 零错误，零差异 |
| 租户隔离 | `make tenant-isolation-check` | 只有 `ClaimTasks`、P0-CR-10 批准的 cp.tenants 调度候选/Schema 检查及 P1-CR-36 批准的 cp.capabilities 精确只读查询白名单；逐条有标记与测试 |
| proto | `buf lint` 与 `buf breaking` | 零错误 |
| DSL Schema | 样例合法/非法 Flow 文件判定一致 | 全部符合预期 |
| Capability | `make capability-lint` 对场景 A 的四个能力 | CAP 规则全绿 |
| OpenAPI | 校验器 + 生成 mock | 零错误 |
| 事件 Schema | 每个 `type` 一份 Schema 与一个样例 payload | 校验通过 |
| 飞书核对表 | C8 §4.1 十行 | 全部从"待核对"变为"已核对"或"已修正"（P0.9 前） |
| 文档入库 | C15、B2 上、B2 下进入 `docs/` | 仓库可见 |

---

## 第九部分　下一步

1. **你回复**：Q1、Q2（B1 §0.3）、CR-01 至 CR-06 是否批准、架构文档 §16.1 与 §9 贴给我或确认"以本包为准"、审计日志保留期的合规结论。
2. **你的团队**：把 C15、B2 上、B2 下提交到 `docs/`；起一个 PG 16 跑 `migrate up` 与 `sqlc generate`；`buf lint`；贴报错给我。
3. **P0.9 负责人**：开工前核对 C8 §4.1 十行飞书事实。
4. **我下一批**：B3，P0-A 工作流引擎原型代码（`internal/execctx`、`internal/workflow/dsl`、`interpreter`、`store`、`engine`、崩溃注入测试），严格按 C15 §6 顺序和 §7 门禁。
5. M0（2026-12-13）冻结契约。
