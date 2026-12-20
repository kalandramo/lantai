# A5 变更单 P0-CR-27：渠道事件的事务交付到 Workflow Trigger

状态：已接受；基础设施与事务接收路径已实现，端到端验证进行中（2026-12-16；用户授权我直接裁决细节）。级别：L2。

## 冲突与缺口

- B2 C8 §3 要求在同一事务写 `ch.inbound_events` 和 outbox，但当前 migration 0004 只有收件去重表与身份绑定表，没有渠道 outbox。
- C15 §2 规定 channel-gateway 只写 `ch.*`，不能借用 `wf.outbox`；因此 C8 的 outbox 没有可落地表。
- A1 §5.2/C15 §2 要求 channel-gateway 以内部 gRPC 向 workflow-engine 发送 Trigger，但仓库没有 Workflow Trigger RPC、触发投递幂等记录或对应的数据库约束。若只新增 `ch` outbox，投递成功后响应丢失仍可能重复创建 Run。
- 现有 `ch.inbound_events` 不保留标准化事件载荷，无法在进程重启后重建 Trigger 请求。

## 决议

1. 新增 `ch.trigger_outbox`，按 `tenant_id` 启用 RLS，保存 `event_id`、标准化 `ChannelEvent` payload、创建时间、重试时间和投递时间。
2. Gateway 在同一租户事务中插入 `ch.inbound_events` 与 `ch.trigger_outbox`；唯一去重键冲突时两者均不重复创建。Webhook ACK 和长连接 handler 仅在该事务提交后成功返回。
3. 新增平台内 `WorkflowTriggerService.TriggerChannelEvent` RPC 契约。为遵守 C15 依赖方向，RPC 携带 tenant/event ID 和 JSON bytes，不直接依赖 channel/gateway 的生成类型。Gateway outbox worker 只负责租户内读取、租约、重试与投递，不读取 `cp.*` 或 `wf.*`。
4. Trigger 接收、收据去重、触发器解析和 PostgreSQL Run 创建仍需在 platform/engine 事务内完成；重复 RPC 必须返回首次处理结果，不重复建 Run。Temporal Run 的外部启动调用不属于该数据库事务；receipt 事务会写入 `wf.temporal_start_outbox`，由 ADR 定义的可重试 worker 提交。
5. `channel/gateway` 不依赖 workflow 实现；RPC/SQL 适配由 `internal/platform` 组合，租户 ID 由已验证的平台渠道安装映射确定，不接受公开请求体中的 tenant ID。渠道 worker 仅在已注册租户上下文中处理 outbox，不做跨租户业务表扫描。
6. RPC 使用 `LANTAI_INTERNAL_RPC_HMAC_KEY` 对完整 ExecContext 做短时 HMAC 签名；接收端先验证签名、期限与请求租户一致，再恢复 ExecContext。

## 影响与回退

需要 migration、`proto` service、生成代码、channel outbox worker、platform Trigger 接收端及 PG16 崩溃/重复投递集成测试。此变更不改变 Feishu/Webhook/本地长连接传输选择；两者共用同一持久入口。回退需停止渠道接收与 outbox worker，保留已接受事件以供重放，不能删除已投递记录。

## 验收

- 同一事件并发入站只落一条 inbox 和一条 outbox。
- 事务失败不留下 inbox 或 outbox；ACK 只在提交后发出。
- Workflow RPC 提交后、Gateway 标记 outbox 前崩溃，重投不产生第二个 Run。
- PG16 集成证明 RLS、租户隔离、重复事件、重试和服务重启恢复。


## 当前实现记录

- 已新增 ch.trigger_outbox 与 wf.trigger_inbox migration，均启用 tenant RLS；channel outbox worker 实现租户内 SKIP LOCKED 租约、有限退避重试与投递标记。
- Gateway 已实现事件校验、trusted ExecContext 租户/工作区比对、identity binding 覆盖渠道自报身份，以及事务存储接口；platform 已实现 inbox 去重与 outbox 同事务写入。AcceptChannelEvent RPC 已加入统一 gRPC service，并通过 HMAC、租户范围校验后调用 Gateway；重复请求会走持久去重路径。
- engine.StartRunTx 已抽出，允许调用方把 PostgreSQL Run 创建纳入既有事务；Temporal 适配器在 receipt 事务写入绑定和 start outbox，后续由 worker 调用 Temporal 并通过投影 Activity 建立 Run；不能据此宣称跨系统单一提交。
- Trigger RPC 接收、请求绑定 HMAC 上下文验证、receipt 与 Run 同事务提交、trigger CEL 条件求值和 PG16 集成用例已实现并通过。用例覆盖匹配条件创建一个 Run、重复请求返回相同 Run、布尔默认值 false 时不创建 Run、Run 创建失败时收据回滚、提交成功但响应丢失后由替代 worker 重投且只保留一个 Run、租约 fencing 和租户/工作区隔离；入站 RPC 集成用例证明身份绑定覆盖渠道自报身份并将重复事件去重。outbox 持久化/租约/投递也已在 PG16 + JetStream 验证。完整服务进程重启接管及长连接到 Go 持久入口的装配仍缺集成证明；CR-27 和 P0.9 仍未完成。

## 运行时装配进展（2026-12-16）

channel-gateway 已加入 appspec 并由 bald 作为独立角色生成和装配。角色启动时创建 PostgreSQL ingress、注册 `AcceptChannelEvent` gRPC 服务、连接 workflow-engine Trigger RPC，并自动运行租户 outbox 投递循环；loopback 目标走明文，远端目标要求 TLS 1.3。服务组件 race 单测、`make test-containers`、全仓 `make test`、结构/依赖/租户隔离/Capability/lint/build/proto/bald 生成及 Deno 验收均通过。

Webhook 与本地长连接 Host 已接入 bald 管理的 Deno 子进程，并共用 Go gateway gRPC 持久入口；Deno HTTP Host → loopback Go proxy → gRPC ingress 集成及 ACK 前持久化验证通过。仍缺完整 channel-gateway 进程重启后的 outbox 接管验收、文件下载和真实飞书应用联调。卡片 Signal 的一次性令牌要求与现有 CardAction proto 不匹配，已另建 P0-CR-28 草案；在架构师裁决前不实现 Signal 消费。
