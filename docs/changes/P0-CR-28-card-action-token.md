# A5 变更单草案 P0-CR-28：渠道卡片 Signal 一次性令牌

状态：已接受；回调消费与 Signal 闭环已实施，卡片发布端令牌注入待接入（2026-12-17，按用户授权由项目架构负责人裁定工程细节）。
日期：2026-12-16。

## 冲突

A1 §10.3 要求交互卡片携带一次性签名令牌，回调须验证令牌与操作者身份后转成 Signal。当前 `events.v1.CardAction` 只有 `message_id`、`action_key`、`value_json`、`signal_name`、`signal_dedup_key`、`run_id`，缺少令牌字段，也没有令牌签发、身份授权、原子消费或重放处理契约。当前 Trigger RPC 对卡片明确返回 `Unimplemented`；不能直接调用 `engine.ReceiveSignal`，否则跳过令牌校验。

## 决议

新增可选 `bytes action_token = 7`，由 workflow-engine 侧的签发器在发送交互卡片时签发。令牌是最多 30 天有效的单用途 HMAC-SHA256 凭证，绑定 tenant、workspace、run、human task、受理 Principal、Signal 名称、dedup key、action key、结果状态和到期时间。签名密钥从 `LANTAI_INTERNAL_RPC_HMAC_KEY` 做用途域分离派生；原始密钥不直接用于卡片令牌。

签发时按工作区核验 `wf.human_tasks.assignee`：`{user: <principal UUID>}` 精确匹配用户，`{role: <role>}` 查询同租户、同工作区的 `cp.members`；升级后使用 `escalated_to`。表达式受理人必须先解析为上述快照形态。卡片回调必须由已映射 Principal 发起，且在消费时重新核对当前任务状态与受理人。关闭、升级或重新分配后的旧令牌失效。

回调事务先幂等写入渠道 receipt，再以 token SHA-256 哈希做单用途消费，并插入 `wf.signals`。同一 human task 只接受一个动作，数据库唯一约束裁决同时到达的 approve/reject。Signal worker 在同一事务中把它转换为现有解释器 `task.completed` 事件、关闭人工任务并推进 Run；工作流事件仍按 C10 记录为 `human_task.completed`。同一渠道事件重投返回原 receipt；同一令牌用于不同事件、不同主体或另一任务时拒绝。

本切片只接受无表单字段的按钮动作；`value_json` 必须是空对象，结果由已签名的 `completed`/`rejected` 决策和 action key 构成。表单结果必须等接入对应表单 Schema 校验后再开放。

## 影响与验证

- 修改 A1/B2 事件契约及 `proto/events/v1/channel.proto`，生成兼容字段；已同步 TypeScript 飞书 Webhook/长连接回调映射。
- 已新增令牌签发与验证代码、消费记录 migration、同事务 Signal 接收路径，以及 Signal 到 `task.completed` 的事务转换；发送交互卡片的上游发布器仍需调用签发器并把凭证写入按钮 value。
- PG16 集成验证有效令牌、过期、篡改、身份不匹配、重复事件幂等、跨事件重放、跨租户隔离及事务回滚。
- 兼容性：新增字段向后兼容，但旧卡片不携带令牌时必须拒绝 Signal。
- 回滚：停止新卡片签发及回调处理，保留已消费记录；不得删除可能仍处有效期内的令牌消费状态。

## 待评审问题

1. 受理人限定为当前 `assignee`/`escalated_to`，不以 Run 发起人代替授权主体。
2. 现有内部 HMAC 密钥通过用途域分离派生专用令牌密钥，避免增加第二个部署密钥。
3. C8 入站 ACK 只在渠道 receipt/outbox 持久化后返回；令牌消费和 Signal 插入在 Trigger 事务中原子完成。
