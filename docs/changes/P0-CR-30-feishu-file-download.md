# A5 变更单草案 P0-CR-30：飞书文件异步下载与对象存储引用

状态：已接受并完成实现，真实飞书应用联调待外部凭证。级别：L2。日期：2026-12-17。

本轮裁决依据：用户已授权由实现方直接作出细节决策，且要求继续按总体设计推进。因此采用下列语义：永久下载失败按“无可用附件”继续投递；事件在全部附件成功或永久失败后才开放 Trigger；对象存储使用现有 S3 兼容服务，凭证只通过 secret 引用。

## 文档与实现冲突

- B2 C8 §3 要求渠道文件在 ACK 后异步下载到对象存储；§4.2 规定 `message.has_file` 和 `files` 只在下载成功后填充。
- B2 C8 `FileRef.file_id` 明确是平台对象存储引用，不是渠道 key。
- 当前飞书适配器把原始 `file_key` 写入 `FileRef.file_id`，同时在下载前设置 `has_file=true`。实现改为私有 `event_json` envelope：通用 `ChannelEvent` 只携带已完成的对象引用，原始 key 只进入飞书专属下载任务表。
- 当前渠道接收路径没有持久化下载任务、对象存储适配器、失败重试状态或“文件完成后才投递 Trigger”的闸门。

该实现会把仅对飞书 API 有意义的临时 key 暴露成平台文件引用，且文件尚未下载时就可能触发依赖附件的流程。继续加下载逻辑前需先裁定持久化流程与失败语义。

## 建议决议

1. 保持 `ChannelEvent.FileRef` 契约不变：`file_id` 只保存租户隔离的对象存储引用，原始 `file_key` 仅留在 Feishu 专属的私有下载任务中，不进入通用渠道模型或 Workflow Trigger。
2. 入站事务仍在 ACK 前原子持久化事件去重记录、文件下载任务和 Trigger outbox。含附件事件的 Trigger outbox 在所有附件处理完成前不可领取；无附件事件保持现有路径。
3. Bald 管理的后台组件按租户处理下载任务，使用飞书消息资源接口流式下载并写入 S3 兼容对象存储。成功后记录对象引用、URI、SHA-256、字节数、媒体类型和加密密钥 ID；随后在同一租户事务更新未投递的 Trigger payload 为已下载的 `FileRef`，再开放该 outbox 项。多附件需全部到达终态后才开放 Trigger。
4. 下载按稳定的 tenant/event/message/file 身份幂等，限制响应体大小并验证实际字节数；失败按有界退避重试。达到上限后记录可观测的终态失败，不把原始 key 或伪造的 `FileRef` 传给工作流；该消息的标准事件按无可用附件处理，以保留 B2 的 `has_file` 语义。
5. 文件下载器放在 `sdk/typescript/channel/feishu` 的平台适配边界；租户任务持久化、对象存储引用写入和 Trigger 放行由 `internal/platform` 组合。`internal/channel/gateway` 保持渠道无关。

## 影响与验收

需要新增租户隔离的下载任务状态与迁移、幂等对象存储端口/适配器、worker 配置与 bald 装配、Feishu 下载端口、Trigger outbox 就绪条件及观测字段；无需新增 proto 字段。对象存储凭证必须使用 secret 引用，不写入配置样例或日志。

验收应覆盖：ACK 发生在任务持久化后；下载或上传失败不提前触发；成功后 `FileRef` 指向对象存储且 hash/大小吻合；重复任务只产生一个对象引用；多文件等待全部完成；永久失败不会把渠道 key 传入 Trigger；跨租户隔离、租约 fencing、进程崩溃接管、租户 RLS 与 outbox 重试。真实飞书应用联调另行依赖测试应用凭证。

## 已裁决

1. 永久下载失败按无可用附件继续投递文本事件，不把渠道 key 或伪造引用传给工作流。
2. 所有附件成功或永久失败后才开放 Trigger outbox；ACK 仍只在接收、任务和 outbox 同一事务提交后返回。
3. 使用现有 S3 兼容服务与 secret 引用，不在渠道组件内新增临时本地文件持久化。
4. 为保持现有 proto 兼容，`event_json` 支持带 `schema_version` 的私有 envelope；旧的直接 `ChannelEvent` JSON 仍继续接受。

## 运行时配置

channel-gateway 通过 Bald 装配 `FileWorkerFactory`。未设置 `LANTAI_CHANNEL_FILE_BUCKET` 时附件能力关闭；设置 bucket 后必须同时提供对象存储访问密钥引用和 secret 密钥引用：

- `LANTAI_CHANNEL_FILE_BUCKET`、`LANTAI_CHANNEL_FILE_ENDPOINT`、`LANTAI_CHANNEL_FILE_REGION`、`LANTAI_CHANNEL_FILE_PATH_STYLE`；
- `LANTAI_CHANNEL_FILE_ACCESS_KEY_SECRET_REF`、`LANTAI_CHANNEL_FILE_SECRET_KEY_SECRET_REF`，可选 `LANTAI_CHANNEL_FILE_SESSION_TOKEN_SECRET_REF`；
- 可选 `LANTAI_CHANNEL_FILE_ENCRYPTION_KEY_ID`、`LANTAI_FEISHU_RESOURCE_ADDR`；
- `cp.secrets` 的 Vault 解析使用 `VAULT_ADDR` 与 `VAULT_TOKEN`（也接受 `LANTAI_VAULT_TOKEN`）。

对象存储密钥的值不进入应用环境变量；应用只读取租户范围内的 secret ref，再从 Vault 解析。缺少 worker 时，带附件入口直接拒绝，保持 fail-closed。

对象存储 HTTPS 端点直接接收 worker 流；本机开发用的 loopback HTTP S3 兼容端点会在 64 MiB 上限内缓冲，以满足 SigV4 对可回放请求体的要求。非 TLS 远程端点在配置时拒绝。

## 2026-12-18 实现验收

- `migrations/0014_ch_file_downloads` 已接入迁移链；文件任务、租约 fencing、有限重试、SHA-256/大小校验、稳定对象 key 和 outbox 就绪闸门已实现。
- 启动装配通过 `FileWorkerFactory` 注入 worker；无 bucket 时不启用附件，有 bucket 但存储或下载依赖不完整时启动失败。
- PG16 + JetStream 集成测试覆盖多附件必须全部完成后才投递、永久失败按无附件继续投递、对象引用不泄漏原始 `file_key`；测试容器已验证并清理。
- 全仓 race、Deno/Feishu Host 集成、vet、lint、build、结构/依赖/租户隔离与 Capability 门禁通过。真实飞书应用凭证和真实 S3/Vault 服务仍需部署环境联调。
- Bald S3 客户端经本机 S3 兼容 HTTP 服务验证未知长度、不可 seek 输入；资源下载器测试覆盖未知长度响应、loopback 限制、认证头与传输错误脱敏。
