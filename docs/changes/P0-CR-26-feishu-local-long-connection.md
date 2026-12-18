# A5 变更单 P0-CR-26：飞书本地长连接接收模式

状态：已接受；Webhook 与本地长连接 Host、Deno→Go 入站协议验收已完成，真实飞书应用端到端待验收（2026-12-17；用户明确批准）。级别：L2。

## 冲突

C15 §2 将 `channel-gateway` 入站协议限定为 Webhook；A1 §10.3 与 B2 C8 也按 HTTP 回调定义验签、challenge、ACK 和重试。用户本机没有公网回调地址，无法从飞书平台直接联调该模式。飞书官方 Node SDK 同时提供由应用主动建立的 WebSocket 长连接。

## 决议

- 保留 Webhook 作为部署环境的标准入站模式，完整保留 C8 的签名、加密、challenge、去重与快速 ACK 规则。
- 增加长连接作为本地开发接收模式。由本地应用使用 App ID/App Secret 主动连到飞书；该模式需要本机出站网络，不要求公网 IP、回调 URL、Webhook Verification Token 或 Encrypt Key。
- 两种传输只负责接收与传递平台事件，随后共用同一 Feishu 规范化、触发判定、去重和持久 outbox 管线；传输回调不直接执行工作流。
- 长连接模式用于单机开发/联调，不作为生产多副本高可用方案。部署配置仍选择 Webhook。
- 不提供自动 fallback：所选传输启动失败即报错，避免服务看似运行但实际收不到事件。

## 影响与回退

- A1 §10.4、B2 C8 与 C15 服务映射需注明双入站传输及其运行范围。
- 本地增加 `LANTAI_FEISHU_TRANSPORT=long_connection`；部署默认/显式配置 `webhook`。App ID/App Secret 两种模式共用；Verification Token/Encrypt Key 仅用于 Webhook。
- 回退时移除本地长连接适配器并将本地联调延后至提供公网 Webhook 地址；事件规范化和持久处理不变。

## 验收

- SDK 长连接事件转换到与 Webhook 相同的消息类型和触发判定输入。
- 缺凭证、SDK 启动失败与停止信号均有确定的失败/关闭行为。
- bald 托管的 Deno 子进程启动长连接，并将事件签名后送入 Go `channel-gateway`；集成测试已验证 HMAC、请求摘要、执行上下文恢复和 `ChannelEvent` 解码。
- 监督器崩溃恢复测试模拟 Deno 进程 ready 后异常退出，确认 bald Component 重新拉起子进程并能正常停机；该测试不代表整个 gateway 进程的 outbox 接管已验收。
- Webhook Host 已实现飞书 challenge、请求体上限、复用验签/解密/标准化和触发规则；由 Go gateway 的 loopback HTTP proxy 暴露固定回调路径，持久化成功后才 ACK。失败返回 503、超限返回 413。
- Deno HTTP Host → Go proxy → Go gRPC ingress 的集成测试通过；Deno 契约测试 19/19 通过。
- Webhook 与长连接都仍需真实飞书测试应用端到端验收；adapter 子进程监督已验证，但整个 gateway 进程重启后的 outbox 接管尚未证明。
- 不把长连接收到事件等同于完整 P0.9：事务性去重/outbox、引擎 Trigger、回复/文件/卡片链路及真实应用验收仍需分别证明。

## 当前进度与下一步

本地 Webhook 与长连接协议链、HTTP/gRPC Host 集成、adapter 子进程崩溃重启测试均已通过。真实应用验收需使用有效的租户/工作区配置和飞书身份绑定，再向机器人发送测试消息，并沿日志与数据库确认事件进入 inbox、outbox、引擎 Trigger 和 Run。验收还需覆盖整个 gateway 进程重启后的 outbox 接管。

暂未证明的能力包括真实应用端到端链路、飞书文件下载、卡片一次性 action token，以及整个 gateway 进程重启后的 outbox 接管；这些仍是 P0.9 的未完成项。
