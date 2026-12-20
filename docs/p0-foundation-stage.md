# P0 底座与事务验收阶段

日期：2026-12-19。基线：6c457a3。依据：A1 总设计、B1 P0.0 至 P0.10、B2 G1、C15 与已接受的 CR-09 至 CR-30。下文按日期追加证据，早期状态以最新验收记录为准。

## 当前验收快照（2026-12-19，优先于下方历史记录）

| 范围 | 已有证据 | 剩余验收 |
|---|---|---|
| P0.0–P0.4 | bald 服务装配、DSL/解释器、PG16 事务和租约、timer/signal/outbox、任务执行器进程崩溃接管；workflow-engine 已完成真实 Bald 进程启动、gRPC health、worker runtime component 启动和 SIGTERM 退出验收 | P0.3 的 3000 tasks/s 尚未达到；多进程 worker 故障接管仍缺 |
| P0.5 | 100k Run 完整 worker 负载：90k 等待、10k 双能力节点；20k 次调用无重复、10k durable 消息；全部执行 Run 的哈希链与完整快照回放一致 | 受控 100 Run/s 的 P95=64.778ms；最新突发 1169.1 tasks/s、P95=3.957s 未达标（预留批次 256）；受控 100 Run/s 下 P95=81.651ms 不代表容量通过；更大 reservation 收益有限，已按 A1 G2 后备路线裁决 Temporal |
| P0.6 | Manager 默认 DenyAll、可信扫描检查、OCI/gVisor 后端与真实 runsc OCI lifecycle；cgroup memory/CPU/PIDs 实际效果；单次使用预热池、双层容量上限和按租户空闲回收；真实 Deno 2.9.3 常驻 Host + 每调用新 Worker 的 gVisor 验收；新增 bald 生命周期组件按租户上下文定时 Reap；CubeSandbox Go SDK 控制面裸调用；最终模板 `tpl-9e3a91e4243e411cadf96e8f` 已完成实例创建、租户文件与插件上传、Host readiness、CubeProxy gRPC Health/Invoke 和销毁闭环，默认无公网，API key 保持可选 | sandbox-manager 对外 gRPC/proto 契约与 appspec 角色装配、更大规模隔离压力、生产出站代理和生产网络联调 |
| P0.7 | Deno 宿主、TS SDK 与 Code Node；真实 Go gRPC 客户端验证权限、上下文精度、超时、Drain、停机 | 本机原型通过，T2 内核隔离依赖 P0.6 |
| P0.8 | Egress Proxy 原型、本地 HTTPS 转发、完整特殊地址阻断矩阵、host 签名短期 bearer 授权器及 bald 独立服务装配骨架；egress-proxy 角色已通过 Bald doctor，组件按 fail-closed 生命周期挂载 CONNECT handler | 动态证书/策略 broker、生产密钥与沙箱网络接线 |
| P0.9 | TS 飞书 Webhook 与本地长连接共用消息标准化；Webhook 和长连接 Host 均由 bald Component 管理，并送入内部 gRPC ingress；事务持久化与 outbox 到 P0 PostgreSQL Workflow 原型原子幂等；PG16 + JetStream 已证明持久化、重投、身份映射、Run 幂等、事务回滚、租户/工作区隔离、租约 fencing，以及 channel-gateway 进程崩溃后的 outbox 接管与 Trigger 去重；21 项 Deno 契约测试、真实 Deno→Go Webhook HTTP/gRPC 集成、adapter 子进程崩溃重启和卡片回调映射通过；卡片一次性令牌消费、Signal 转 `task.completed`、人工任务关闭与 SLA 竞态已实现并通过 PG16 集成；异步文件下载任务、文件多附件闸门、永久失败降级、S3 对象引用、Bald S3 本机兼容端点和 payload 脱敏也通过集成/单测；真实飞书私聊事件已完成长连接→Go ingress→持久化 accepted→outbox→workflow Trigger RPC，并用本地无副作用 Flow/Trigger 验证创建并成功完成 Run | 生产 S3/Vault 联调、生产 Flow/Trigger 与卡片发布端的动作令牌注入。此 PG Trigger 路径是 P0 原型，不代表 D4/D5 的生产 Temporal 路径 |
| P0.10 | PG 后端未达性能门槛；依据 A1 后备路线裁决采用 Temporal，D4/D5 与决策日志已更新；当前宿主环境已验证 gVisor 的 memory/CPU/PIDs cgroup 效果，egress proxy 完整特殊地址阻断矩阵也已通过；Workflow/Activity worker 已纳入 workflow-runtime 的 Bald 生命周期，Temporal-only 配置具备启动与停机接线；Channel Trigger 已切到 Workflow Port | Temporal 生产启用仍要求真实 capability Broker、部署恢复演练和 PostgreSQL 投影一致性门禁；默认仍保持 PG 适配器路径，避免未配置 Temporal 时改变开发环境行为 |

本轮常规门禁与独立 PG16 + JetStream 集成、Deno 验收通过；当前结构、依赖、租户隔离检查、lint、build 与全仓 race 也再次通过。完整 100k worker 负载正确性通过，但性能断言仍失败。capability-lint 为 4 个有效 Manifest、0 错误，保留不可逆能力已要求审批的警告。临时集成容器均已删除。上述通过不覆盖突发容量失败和未交付项。

2026-12-19 P1-A/B 基础接线：新增 internal/workflow/port.Backend 作为 API、Channel、Agent 到执行后端的唯一控制边界；Temporal adapter 已实现 Start/Signal/Cancel/Query 的租户与 Run 作用域校验，取消通过 Workflow signal 进入解释器事件链；PG 投影增加可重试的 Start/Transition 幂等入口，持久命令支持稳定序列化往返。该批次只完成控制面与投影基础，不宣称 Temporal Workflow/Activity worker、部署恢复或生产切换已完成。

2026-12-19 P1-A/B 幂等复验：PG16 + JetStream `make test-containers` 通过。修复 PostgreSQL `jsonb` 往返对空 map、RawMessage 空白和键顺序的规范化差异，Temporal StartProjection 与 ApplyProjectionTransition 重试现在按 JSON 语义校验，并返回确定性的解释器状态；Run 启动和 transition 重试集成用例、租户隔离、任务/定时器/信号/outbox 事务用例在 race 模式下通过。

2026-12-19 P0 性能固定配置复测：在释放常驻 OrbStack/PG 进程后，按 concurrency=64、task batch=100、scheduler reservation=1024 对 100k Run 突发负载连跑三轮。吞吐分别为 1,415.2、1,661.4、1,644.5 tasks/s，调度 P95 分别为 757.544ms、439.304ms、370.185ms；中位数 1,644.5 tasks/s / 439.304ms。三轮 correctness、回放和 worker 错误检查均通过，但 3,000 tasks/s / 200ms 门槛仍失败。原始数据见 docs/measurements/p0/workflow-100k-burst-20261219.json；继续按 A1 G2 走 Temporal 执行后端。

2026-12-19 P1-A/B worker 生命周期与 Workflow Port 接线：workflow-runtime 增加可选 Temporal 客户端、Namespace、Task Queue 配置；Temporal-only 配置会跳过 PG worker。Channel Trigger 通过 `port.Backend` 启动 Run，PG 适配器在触发收据事务内提交 Run，Temporal 适配器由 Workflow/Activity 完成 PG 投影。Temporal Workflow 在每次投影后调用受租户上下文约束的 outbox Activity，由 JetStream publisher 完成稳定 ID 发布并标记 `wf.outbox.published_at`。启动失败使用独立清理上下文回收已构造的 worker；Activity 从 Temporal activity context 恢复 Run context，Broker、数据库事务、outbox 发布和停机传播取消信号。停机超时会保留数据库/客户端资源直到 Temporal worker 的异步 Stop 完成，避免仍运行的 Activity 访问已关闭资源。Temporal 路径仍要求已装配 capability.Broker；Workflow 对 SignalID/DedupKey 做确定性去重，避免重试信号重复推进解释器。生产恢复演练与部署门禁仍未完成。

2026-12-18 CR-30 文件链路验收：worker 按租户领取下载任务、校验大小与 SHA-256、租约 fencing 后写入平台对象引用；所有附件到成功/永久失败终态后才开放 Trigger outbox。新增 Bald S3 兼容客户端本机 HTTP 端点上传测试（未知长度不可 seek 输入），限定非 TLS 端点只能是 loopback；HTTPS 保持直接流式上传。资源下载器覆盖未知长度 Feishu 响应及传输错误脱敏。全仓 race、lint、build、结构、依赖、租户隔离、Capability 与 Bald 生成门禁通过。真实飞书/S3/Vault 服务仍待部署联调。

2026-12-18 P0.6 cgroup 实际效果复验：在当前 OrbStack ARM64 Linux VM 以 LANTAI_GVISOR_IGNORE_CGROUPS=0 make test-gvisor-containers 通过真实 runsc 验收。memory.max=256 MiB 对 320 MiB 触页负载产生 memory.events:max 增量并将峰值限制在约 256 MiB；cpu.max=500000 1000000 令忙循环产生 cpu.stat:nr_throttled 增量；pids.max=32 令进程突发被拒绝且 pids.events:max 从 3 增至 4。warm checkout + Deno Worker 约 51ms，cold sandbox + Host + Worker 约 472ms。sandbox-manager 对外 gRPC/proto 契约和更大规模隔离压力仍待后续契约与环境验收。

2026-12-18 P0.8 阻断矩阵补验：egressproxy 单测按代码中的全部 IPv4/IPv6 特殊用途网段逐项验证解析拒绝，同时保留私网、环回、metadata、混合 DNS、NAT64、固定 IP 拨号和公网 IPv6 通过/拒绝路径。go test ./internal/sandbox/egressproxy -race -count=1 通过；动态证书/策略 broker、生产密钥与沙箱网络命名空间接线仍待部署契约。

2026-12-18 P0.9 本机真实飞书长连接启动验收：使用 zsh 中已配置的 Feishu App 凭证、Bot open ID、租户 key 及本地开发租户/工作区绑定，直接启动 `cmd/lantai-channel-gateway`。Bald 装配成功启动 channel-gateway runtime、Deno Feishu adapter 和 loopback 资源服务；适配器完成飞书平台 WebSocket 握手并输出 `component=feishu-ingress,status=ready,transport=long_connection`。本机 PostgreSQL 已从 dirty migration 10 修复并前进到 migration 14。随后真实私聊事件已到达 Go ingress，但因本地开发租户尚未建立 `ch.identity_bindings` 而按 fail-closed 规则记录为 `rejected`，没有创建 Trigger outbox；已通过飞书通讯录解析开发账号 `open_id` 并写入本地映射。当前尚未观察到映射后的第二条真实事件，因此 `accepted`、outbox 投递和 Trigger 仍待再次发送消息后验收。

2026-12-18 P0.9 本机 Vault/S3 联调验收：启动本机 Vault 开发容器和 S3 兼容服务，向 Vault 写入开发凭证并只在 `cp.secrets` 保存租户范围 secret ref；使用项目真实 `channelVaultSecretResolver` 和 Bald S3 客户端完成对象上传。验证了 loopback HTTP S3 端点、非 seek 输入、对象引用生成以及凭证不进入对象 URI；临时联调测试文件已删除，生产 S3/Vault 部署仍属于外部环境验收。

2026-12-18 P0.0 workflow-engine 进程验收：本机共享 zsh 环境变量使 Bald StrictContract 首次拒绝 `feishu`、`tenant`、`workspace` 业务段；按现有本地开发配置约定将这些共享段显式加入 workflow-engine 与 egress-proxy 的角色契约，并补充契约单测。修复后用本机 PostgreSQL 16 和 NATS JetStream 启动 `cmd/lantai-workflow-engine`，日志确认 `workflow-runtime` component started、Bald app started；gRPC health probe 返回 `SERVING`，向进程发送 SIGTERM 后日志确认 graceful shutdown 且退出码为 0。该证据覆盖完整 Bald worker 服务进程启动与停机，不覆盖多进程任务故障接管或 P0.3 吞吐目标。

2026-12-18 P0.9 真实飞书消息闭环验收：在长连接 gateway 与 workflow-engine 同时运行时，第二条真实私聊事件进入 Go ingress，`ch.inbound_events.status=accepted`，对应 `ch.trigger_outbox` `attempts=1` 且 `delivered_at` 已写入；workflow-engine 的 `TriggerChannelEvent` RPC 返回 OK，`wf.trigger_inbox` 已持久化。此前本地租户没有启用的 `channel.message` Trigger，故 `run_ids=[]`；补充本地无副作用验证 Flow/Trigger 后，新私聊事件已生成 `run_ids`，并在 `wf.runs` 中以 `state=Succeeded` 完成。该夹具只证明本机 PG Trigger 原型的真实消息闭环，不代表生产 Flow/Trigger 或 Temporal 路径。

2026-12-18 P0.9 长连接时间戳修复：真实事件暴露 Feishu `message.create_time` 已是 Unix 毫秒，而适配器此前统一按秒乘 1000，导致时间落到公元 58932 年并被 Run 启动校验拒绝。`webhook.ts` 现按数值范围同时接受秒和已是毫秒的输入，Webhook 秒级时间仍保持原语义；新增 Deno 回归测试覆盖长连接毫秒值。修复后再次发送真实私聊消息，得到 `accepted` 入站、outbox `attempts=1` 且已投递、`wf.trigger_inbox.run_ids` 非空，目标 Run 最终 `Succeeded`。

完整 Broker、Agent Runtime、控制面与设计器按 B1 属于后续 P1 工作包；提前实现的能力目录与 Broker 调用管线核心不代表生产适配器已完成。P0 尚未全部验收；本轮能在本地完成的实现与验证已经完成，外部依赖见当前验收快照。完整负载的环境、未达标数据与复现方式见 docs/p0-load-report.md。

## 历史实施记录

2026-12-17 后续 cgroup 复验在当前 OrbStack ARM64 Linux VM 内使用 host cgroup namespace，通过 env LANTAI_GVISOR_IGNORE_CGROUPS=0 make test-gvisor-containers。runsc PID 所属 cgroup 的 memory.max=268435456、cpu.max=500000 1000000、pids.max=32；320 MiB 持续触页负载令 memory.events:max 增加、memory.current 峰值封顶 256 MiB；一秒忙循环令 cpu.stat:nr_throttled 增加。此前 CPU period 为 100000，等于 5 核；已改为 1000000，使 500000 quota 表示 0.5 核。PID 压力负载会让当前 runsc exec RPC 中断，故只核验了 pids.max 配置值，未宣称 PID 限制效果通过。生产沙箱服务装配、定时租户 Reap 调度与更大隔离压力仍缺。

2026-12-17 P0.6 Deno Host/Worker 验收：真实 gVisor 预热实例启动仓库内 sdk/typescript/host/main.ts，Host 在启动阶段用受限 Worker 只预加载 Code Node 模块，不执行用户函数；每次 PluginService Invoke 创建新 Worker，Worker 权限禁止网络、写入、环境、运行、FFI、系统和动态 import。通过沙箱内真实 Go PluginService 客户端调用 examples/uppercase.ts，结果正确；warm checkout + Host 健康确认 + 首次新 Worker 约 54ms，第二次新 Worker 约 24ms，低于 A1 <100ms；cold sandbox + Host 启动 + Worker 约 512ms，低于 <2s。此证据覆盖 P0.7 的 T2 运行路径与预热 SLO，不覆盖 manager bald 服务装配、定时 Reap 或更大规模压力。

2026-12-17 P0.6 Reap 生命周期组件：新增 internal/platform/sandbox_manager_component.go，由 bald Component 独立管理租户上下文发现、按固定间隔调用 Pool.Reap、取消与停机等待；测试覆盖缺失依赖、重复启动、重复停止、按租户回收和错误回调。该组件已具备平台装配边界，但 sandbox-manager 的内部 gRPC 服务与 appspec 角色仍未接线，因为仓库没有已批准的 sandbox proto/请求字段；按 C15/A5 不在本轮擅自发明协议。

2026-12-17 P0.6 预热池增量：`internal/sandbox/manager` 新增单次使用的 Pool，按租户、workspace、principal、policy version、data class、插件摘要、网络白名单和归一化资源限额匹配预热实例；每次领取重新核验权威扫描记录。使用完的实例销毁，不返回空闲队列，避免跨调用保留内存和文件。创建中与清理失败的实例均计入全局/单租户容量；回收在当前租户内进行，清理使用独立且有界的取消上下文，失败可重试。`go test ./internal/sandbox/... -race -count=1` 通过，覆盖跨租户/跨策略隔离、扫描撤销、单次使用、过期回收、并发创建容量、失败清理与取消后的回收；结构和依赖门禁通过。这证明池的管理语义，尚未测得真实 Code Node 的冷启动与预热开销，也未完成 bald 服务装配。

同日真实 runsc 预热池集成：`make test-gvisor-containers` 在 Ubuntu 24.04 ARM64、runsc release-20261207.4 下通过。两个租户分别完成独立预热、warm checkout、使用后 runtime/bundle 销毁，以及空闲实例到期 Reap；checkout 实测约 8–12μs，预热创建约 11–14ms。工作负载是 `/bin/sleep`，这些数字不含 Deno/Code Node 执行，不能作为 A1 的 `<100ms` 预热命中指标。该环境使用 `-ignore-cgroups`；cgroup 已开启的真实资源限制效果仍未验收。Pool 提供逐租户 `Reap(ctx)`，生产定时调度与 bald Manager 装配尚未实现。

2026-12-17 P0-CR-28 回调闭环：`CardAction` 增加 `action_token`；飞书 Webhook 与长连接解析器校验按钮动作并映射 token、Run、Signal 去重键和操作者。channel ingress 在租户事务内写入渠道 receipt、单用途 token hash 和 `human_task.completed` Signal；workflow engine 按当前 Run/human task 快照把它转换为现有 `EvTaskCompleted`，原子关闭人工任务、消费 Signal、标记 token 已应用并推进解释器。Due SLA timer 会识别事件时间早于截止时间的未消费卡片动作并让出处理，避免点击与超时竞态。PG16 + JetStream 集成、Go race、Deno 21 项契约测试通过。真实飞书应用联调、文件下载和发送卡片时调用签发器注入按钮 value 仍待完成。

2026-12-17 P0.8 出站拒绝路径补验：新增真实 CONNECT 入口测试，覆盖私网、环回、metadata、共享地址、文档/基准地址、IPv6 ULA、IPv4-mapped metadata 与 NAT64 内嵌 metadata 等 10 类 DNS 结果。测试确认代理在证书签发和上游拨号前拒绝，并记录拒绝审计；`go test ./internal/sandbox/egressproxy -race -count=1` 通过。这补强地址阻断入口证据，尚不代表完整阻断矩阵、bald 服务装配或生产沙箱网络接线完成。

2026-12-17 P0.6 cgroup 验收入口修正：`test/chaos/run_gvisor.py` 原先未把 `LANTAI_GVISOR_IGNORE_CGROUPS` 传入 Docker，导致设置为 `0` 仍默认加 `-ignore-cgroups`。现将开关显式传入容器并限制为 `0/1`，集成用例也会打印实际模式。默认兼容模式 `make test-gvisor-containers` 通过，日志明确标记 cgroup 被忽略；在当前 OrbStack 容器中以 `LANTAI_GVISOR_IGNORE_CGROUPS=0 make test-gvisor-containers` 尝试真实 cgroup 时，runsc 因写 `/sys/fs/cgroup/cgroup.subtree_control` 返回 `device or resource busy` 而无法创建实例。真实 OCI 资源限制效果仍未验收，需在支持委派 cgroup 的 Linux 环境完成。

以下按当时工作进展记录，其中“尚未完成”等表述以本页当前验收快照为准。

## 本阶段初始交付

1. 核对已有决议，登记并解决契约冲突；不把旧文档中的“等待 Q1/Q2”重新作为前置审批。
2. 通过 appspec 与 bald Provider 启动 workflow-engine gRPC 服务；已验证健康检查、gRPC 请求审计和 SIGTERM 停机。生成物由 bald 维护；timer/signal/outbox worker 生命周期已接入，普通 capability task 执行原型已通过 PG16 用例；Run 执行上下文快照已落库并在执行前校验，但生产 Run 创建入口与完整 Broker 仍待完成。
3. 给现有事务应用器补齐生产可用的事务入口和真实 PostgreSQL 16 集成验收：提交、回滚、乐观锁冲突、重复输入、租户隔离、连接中断恢复。测试数据库不可达必须失败，不能 Skip。
4. CI 执行同一套验收，记录 G1 缺项和后续 B3/B4 工作。

本阶段不宣称 G1 全包冻结或 G2 通过；普通任务 worker 完整调度、完整 transition 级规模/延迟、生产沙箱、Deno、飞书端到端仍按原路线图推进。100k Run/Task 数据库领取原型结果见 docs/p0-load-report.md。

## 最新验收（2026-12-16）

Capability 目录已实现 C6 Manifest 注册校验与输入/输出 JSON Schema 编译；禁止远程 Schema 引用，校验补偿目标、任意长度补偿环和重复版本。CI 的 capability-lint 与运行时共用解析器，缺失目录或空清单集会失败。场景 A 的四份 manifest 已齐备；不可逆的 contract.revert_status 示例按 AGENTS.md 第 5 条显式要求审批。此项只证明契约和校验器，连接器实际行为仍待验收。

Broker.Service 已实现按固定 ExecContext 调用目录、鉴权端口、预算账本端口、Schema 校验、限流端口、幂等账本端口、Provider、输出校验和审计的管线。单测验证固定策略身份传播、Provider 截止时间收紧、同键成功结果复用、同键异体拒绝、预算/权限/Schema 拒绝、未确认副作用分类及审计失败不泄漏输出。策略、预算、限流、幂等和审计的持久化端口及生产服务装配仍未实现，不能据此宣称完整 Broker 已接入。

本轮在新建的独立 PostgreSQL 16 与 NATS JetStream 容器上，从空库应用 migrations 1 至 11 的现有迁移并运行 make test-integration，全部通过；测试后两个临时容器均已删除。全仓 structure-check、dep-check、tenant-isolation-check、capability-lint、lint、build、race 测试和 bald-gen-check 均通过。capability-lint 为 4 个有效 manifest、0 错误，保留不可逆能力的说明性警告。Run 启动入口已经补齐；API 触发接线和完整任务 worker 进程崩溃接管仍待完成。

P0 总目标继续按 B1 P0.0 至 P0.10 验收。尚未完成完整 transition/调度负载、任务进程崩溃接管、gVisor 后端与资源/租户隔离实测、Deno Code Node、飞书真实应用端到端及 G2 决策记录。当前改动仍在工作区，待全部 P0 验收完成后再提交和推送。

## 最新增量（2026-12-16）

能力目录新增严格的 C6 Manifest 解析、输入/输出 JSON Schema 编译、远程 Schema 引用阻断、补偿目标与任意长度补偿环校验；capability-lint 与运行时共用校验器。场景 A 的四份 manifest 已齐，不可逆的 contract.revert_status 示例显式要求审批。Broker.Service 新增调用管线核心与单元验收；持久化策略、预算、限流、幂等、审计端口及生产装配仍待实现，不能据此宣称完整 Broker 已接入。

新增 capability task 执行器进程崩溃验收：子进程在外部幂等端点已提交效果、Run 结果尚未提交时退出；替代进程等数据库真实租约到期后领取同一任务，以原键重试，验证请求两次、外部效果一次、Run 最终成功且任务被原子消费；重复投递不再调用端点，事件哈希检查与纯函数回放得到一致终态。该测试覆盖真实执行器与外部幂等端点，不代表生产 Broker、完整 bald worker 服务重启或性能验收。

make test-containers 新增一次性 PG16 + JetStream 验收入口，从空数据库迁移至当前版本，运行全部集成测试，成功和失败均清理本次创建的容器。本轮已运行并通过，临时容器已删除。全仓 race、lint/build、结构、依赖、租户隔离、Capability 与 bald 生成检查通过；新增能力目录与 Broker 校验测试也通过。P0.5 的完整负载、P0.6 gVisor 资源/租户隔离、P0.7 Deno、P0.9 飞书真实应用与 P0.10 决策仍未完成，工作区尚未提交和推送。

## A5 裁决（2026-12-15 已接受）

| 编号 | 级别 | 冲突与拟议处理 | 影响与回退 |
|---|---|---|---|
| P0-CR-01 | L3 | CR-16 记录的 approve/reject/fail 与上位契约不一致。approve 禁止；manual 保持 waiting、不自动处置。escalate 在处置时转交 `escalate_to` 并再等待一个 due 窗口，窗口结束后保留人工等待且不再续期。已发布 FlowVersion 按版本保留原语义，新语义仅适用于新发布版本。 | manual 已实现；本轮补齐 escalate 和 DSL 编译支持；旧 FlowVersion 不原地改写。 |
| P0-CR-02 | L2 | C4/C6 缺少 CR-24 已实现的 pending 占位状态。拟明确 pending 由引擎事务创建，Broker 原子领取为 in_flight；仅成功结果可复用，outcome_unknown 不自动重试。 | 明确状态所有权，不在本阶段假造完整 Broker；兼容新增状态，回退须停派发后处理 pending。 |
| P0-CR-03 | L2 | bald 生成器拥有的 `internal/bootstrap` 可按需使用 bald 能力；必要时可在 bald 实现所需能力。业务域仍按各自依赖边界使用平台接口。 | 用户 2026-12-15 批准 P0-CR-09 的扩展范围；depcheck 仅对 bootstrap 生成树开放 bald 前缀，其它域不变。 |
| P0-CR-04 | L3 | A1 插件生命周期方法与 C7 三个 RPC 不一致。拟保留三 RPC 为当前线协议，其余生命周期由宿主内部编排；若需要新增 RPC，单独定协议版本。 | 本阶段不实现插件宿主，确认后更新对应章节；不预留 proto 字段。 |
| P0-CR-05 | L3 | C5 wait.until 写时间表达式，CR-15 和实现注释提到 CEL 复评。拟维持 CR-15 的显式不支持，本阶段不扩展 until，待 B3 明确时间/条件二者之一及唤醒来源后实现。 | 不改变现有行为，仅登记决策依赖。 |
| P0-CR-06 | L2 | C10 是新持久事件唯一 canonical contract；补齐事件 Schema 与解释器映射。旧事件保留原字节及哈希链，按版本读取，禁止重写历史行。 | 新格式须带 schema version；旧格式兼容读取。回放入口按两种格式解码。 |
| P0-CR-07 | L2 | 候选租户来自 active cp.tenants；持久化状态维护多副本加权轮转；每次逐租户构造 ExecContext，业务查询继续受 tenant_id 与 RLS 限制。 | 选择器状态存于 cp.tenants 租户行；PG16 集成测试覆盖权重分配与并发选择。不增加 wf.* 跨租户扫描。 |
| P0-CR-08 | L2 | `sla.escalate_to` 改为可选；省略与显式空对象均表示不升级。`action: escalate` 需有非空升级目标。 | 已同步 Schema 与 DSL 静态检查。 |

CR-01 中 `approve` 的优先级冲突按上位约束裁决：超时动作不得自动批准。`manual` 到期后保留等待中的人工任务。`escalate` 向配置目标转交并等待一个额外 SLA 窗口，到期后保留人工等待且停止计时；发布版本冻结语义，历史版本不重写。CR-03、06、07、08 的处理如上表，用户已接受全部建议。

CR-20 已接受的 workflow 事件链算法不与 C10 审计链合并：wf.run_events 使用 CR-20，aud.audit_events 按 C10 单独定义。二者属于不同数据流。

## 验收证据

2026-12-15 在 PostgreSQL 16.16 空数据库 `lantai_b3_finalcheck` 上执行 migrations 1、2、3、6、7，全部成功。

- `LANTAI_TEST_DB_DSN=... make test-integration`：在上述空库通过，含事务原子性、快照/事件序号、乐观锁竞争、重复提交、RLS、连接中断后重试，以及任务领取/续租/旧租约 fencing/释放/过期重领/任务完成原子性和 `ReceiveSignal` 租户隔离/重复去重。集成测试要求 `LANTAI_TEST_DB_DSN`，缺失即失败。
- `make structure-check dep-check tenant-isolation-check capability-lint`：全部通过。Capability lint 对既有 `contract.revert_status.v2` 给出无补偿警告。
- `make sqlc-generate`：通过。
- `bash /Users/moweilong/.agents/skills/dev/scripts/gate-all.sh --root . --json --base cdf573c --native-arch tools/depcheck --race --allow-mod-changes`：build、vet、test、race、lint 通过；原生架构契约由 dep-check 验证通过。
- 独立审阅：未发现当前阶段范围内的 blocking/major 问题；审阅确认 timer/outbox 领取与派发循环仍属未完成项。
- `go test ./internal/workflow/interpreter -run='^$' -fuzz=FuzzReplayIsByteDeterministic -fuzztime=3s`：通过，312,442 次执行；独立复核该用例通过。
- PostgreSQL 16 集成覆盖 `ReceiveSignal`：同一 `(tenant, run, name, dedup_key)` 重复提交只保留首次 payload，缺失/越租户 Run 被 RLS 与租户条件拒绝。

2026-12-15 追加验证：任务完成入口现在要求命令列表以唯一的 `AppendRunEvent` 开头，且事件必须是当前节点/attempt 的成功或失败事件；拒绝其后附加第二条持久化事件。独立复审确认该检查覆盖 `Applier` 的全部事件写入路径。新增“合法首事件后追加异节点事件或 `run.cancelled`”回归用例。

- `make test` 与 `gate-all.sh --race`：全仓 race 测试、build、vet、lint 通过；`structure-check`、`dep-check`、`tenant-isolation-check`、`capability-lint` 通过。Capability lint 仍仅提示既有 `contract.revert_status.v2` 无补偿警告。
- 本轮首次重跑 PG 集成测试时使用的本地 DSN 密码不匹配，测试未启动；改用测试容器配置的凭据后，在 `lantai_b3_finalcheck` 上重新运行 `make test-integration` 并通过。

outbox 改动后再次执行：`make test-integration`（PG16）通过；`gate-all.sh --race` 中 build、vet、test、race、lint 通过；`make structure-check dep-check tenant-isolation-check capability-lint` 通过。Capability lint 保留既有 `contract.revert_status.v2` 无补偿警告。

本轮新增逐租户 outbox 发布原语：数据库行锁分配并发批次，外部发送使用稳定 `outbox_id`，只有发送成功才在同一事务标记已发布；事务回滚后消息可重试，重复发送由稳定 ID 支持下游去重。PG16 集成测试覆盖发送中途失败后的整体回滚、重试、租户隔离、稳定 ID 和并发 worker 跳过已锁行。此实现按契约提供至少一次，不添加租约列；批次上限 100，发送调用受 `ExecContext.Deadline` 限制。发送期间事务持有行锁，后续需通过负载数据确认可接受性。平台级租户轮询/公平性尚未解决。

追加 outbox 进程崩溃注入：PG16 集成测试通过。子进程在持有待发 outbox 行锁、进入发布回调后退出；父进程验证事务回滚、记录仍待发布，并以同一 outbox_id 重试成功。该测试验证 outbox 发布器的进程崩溃恢复，不等价于完整 workflow worker 的任务执行崩溃测试。

新增逐租户 timer 到期处理原语 `ProcessDueTimers`：在 `ExecContext` tenant 下用 `FOR UPDATE SKIP LOCKED` 锁定到期 timer，在回调前写入 `fired_at`；二者和回调写入位于同一事务，使解释器回调能删除当前到期 timer 而不触发后续标记更新失败。PG16 集成测试验证回调失败回滚、同一回调删除当前 timer、跨租户隔离和并发 worker 跳过锁定行。它尚未绑定解释器 timer 事件与 Run 状态迁移，也没有完整 worker 崩溃接管测试。

补齐 C5 `human_task.on_timeout.action: manual`：DSL 合法值现可编译到解释器 IR；SLA 到期只取消 timer 并清理 timer 元数据，Run 保持 waiting、人工任务保持打开，后续 `task.completed` 仍可结束节点。覆盖编译映射与解释器到期/后续完成人工任务的回归测试通过。

timer 原语追加进程崩溃注入：PG16 race 集成测试通过。子进程在 timer 回调已写入 outbox、仍持有 timer 事务时退出；父进程确认 timer 仍待处理且回调写入已回滚，随后重试并在同一事务提交 fired 标记和 outbox 写入。该证据只覆盖 timer 回调原语，不代表完整 workflow worker 的任务执行、解释器推进和租约接管已通过进程崩溃验收。

本阶段已补齐租户内 timer→解释器事务推进、signal 消费和逐租户 outbox 发布；bald 生命周期组件将 PostgreSQL pool、JetStream publisher、CEL interpreter、FlowVersion resolver 与共享租户选择器装配为 worker。普通 capability task 领取与执行原型、Run 启动入口已补齐，但当前服务装配未注入生产 Broker。完整进程崩溃接管与端到端规模测试仍未完成。

## 后续门槛

P0-CR-06 的具体差异：A1 §7.5 要求从持久状态/事件恢复工作流；B2 C10 定义的事件名与 payload 字段和原解释器事件不同，且部分旧 eventPayload 会丢弃 node_id、attempt。按已接受决议，新事件遵循 C10，旧事件原样保留并按版本解码。C10 写入格式、版本化读取、哈希链校验、FlowVersion resolver 与纯函数回放入口已实现；resolver 的真实数据库集成与端到端恢复验收仍未完成。P0-CR-07 的租户发现冲突已由 P0-CR-10 明确允许平台 scheduler 读取 cp.tenants 行内调度元数据与轮转状态；租户业务表仍逐租户查询。

### A5 裁决依据与实现影响

CR-06 的代码/文档差异已核对到具体字段：C10 的 `run.state_changed` 覆盖启动与取消状态变化；C10 要求节点事件含 `node_id`、`iteration_key`、`attempt`，timer 事件含 `kind`，signal 使用 `name`。已实现新写入事件映射和 schema_version=1 payload，补了对应 JSON Schema；`DecodeRunEvent` 同时读取新格式与旧格式，历史行不改写。新增 `ReadRunEvents` 与 `ReplayRun` 提供按 tenant/run 读取和纯函数状态重放入口。迁移 0008 为旧行设置版本 0，新行写版本 1；哈希仍按 CR-20 原字段计算，未改变历史哈希。FlowVersion resolver 已实现并接入 runtime；真实数据库 resolver 集成与端到端恢复联合验收、Schema payload CI 校验仍未完成。

CR-07 的原始冲突是 A1 要求按租户加权轮转，而 AGENTS.md 第 8 条只显式豁免 ClaimTasks。P0-CR-10 已按 A5 裁决并同步护栏：platform scheduler 只能读取 cp.tenants 的 tenant_id/status/scheduler_weight/scheduler_current_weight；timer、outbox、signal、Run、event 等业务查询仍逐租户并受 RLS 保护。smooth weighted round-robin 状态随 cp.tenants 行持久化，选择器、权重迁移、wait/signal/timer/outbox worker 与 bald 生命周期接线已实现；多副本 PG 验收未运行。

### B3 SRS 对照

| B1 SRS / A1 P0 项 | 当前证据 | 状态 |
|---|---|---|
| FR-WF-02 DSL 发布静态校验 | `internal/workflow/dsl/check_test.go`、`internal/workflow/engine/compile_test.go` | 已有实现与样例测试；尚未对照完整 D4 校验用例集 |
| FR-WF-03 纯函数解释器 | internal/workflow/interpreter 无 IO；TestReplayIsByteDeterministic、FuzzReplayIsByteDeterministic、DecodeRunEvent 与 ReplayPersisted | fuzz 针对 demo flow 的合法事件路径，检查分支、时间变化、重放输出一致和输入不变（此前 3 秒运行 312,442 次）。持久事件解码与纯函数重放入口已实现；哈希验证、生产 FlowVersion 加载和完整崩溃恢复验收未完成 |
| FR-WF-04 状态与后续任务/定时器/outbox 同事务 | StartRun、ApplyTransition、ApplyTaskTransition；PG16 Run 启动、任务提交、回滚、断连与竞争集成测试 | Run 初始身份快照、首事件和首个任务原子提交已证；timer/signal 事务推进已证；worker 故障接管与事务冲突重算未证 |
| FR-WF-05 任务租约、心跳、过期接管 | `task_lease.go`；PG16 竞争、续租 fencing、过期重领测试 | 已证 |
| FR-WF-08 wait 时间/信号持久化并在重启后恢复 | ProcessDueTimerTransitions 与 ProcessPendingSignals 按租户锁定 Run，校验快照序号，使用注入的 FlowResolver 推进解释器，并在同一事务写事件、命令和快照；JetStreamOutboxPublisher 用稳定消息 ID 同步等待 JetStream 确认；PG16 核心事务用例覆盖成功、回滚重试、C10 事件版本、哈希链与租户隔离 | 租户内闭环与 bald worker 生命周期已接入；scheduler/resolver 的新集成测试因未配置 LANTAI_TEST_DB_DSN 尚未执行；普通任务执行、整进程重启接管和规模测量未完成 |
| P0.5 / NFR-PERF-02 崩溃注入、100k Run、调度 P95 | 新增 test/chaos/workflow_load.sql，PG16 三轮创建/领取 100k Run/Task，准确领取率 100%，Claim batch P95 中位数 36.185ms；原语级 timer/outbox 子进程崩溃测试已过 | 部分完成；不含完整 transition 与调度器，不代表 NFR-PERF-02；普通 task worker 故障恢复未完成 |

因此本阶段已完成事务、任务租约、Run 启动和 wait/signal/timer/outbox 执行纵向切片，并打通普通 capability task 的测试执行路径。B3 的完整验收还需要接入生产 Broker、完整进程故障接管、端到端规模测试，以及 D3/D4/D5 对应的可执行方案和数据；不能将单次 make test-integration 通过外推为这些项目已通过。

P0-CR-13 已按 A1 裁决并实现：`wf.runs.execution_context` 保存不可变 Run 身份快照，历史 Run 保持 NULL 并在 Broker 前 fail-closed，节点字段按任务派生。下一步实现并装配具备策略、预算账本、Schema、限流、幂等和审计的 C6 Broker，并补齐 Run 创建入口；随后完成 capability worker 进程崩溃接管和完整 transition 负载。G1 仍须逐项证明：proto、DSL 合法/非法样例一致性、场景 A 四个能力、OpenAPI 校验与 mock、事件 Schema 与样例。P0.6/P0.7/P0.9 的生产沙箱、Deno 示例和飞书端到端也尚未完成。G2 需完整调度、沙箱冷启动、出站代理数据及相应决策记录。

2026-12-15 追加验收：迁移 0008 `wf_run_event_schema_version` 已应用至 PostgreSQL 16.16 测试库。`make test`、`make test-integration`（PG16）通过；`make lint build tenant-isolation-check capability-lint` 通过，tenant-check 仅提示既有 `ClaimTasks` 白名单例外，capability-lint 仍提示既有 `contract.revert_status.v2` 无补偿警告。C10 事件写入/读取字段和 generated SQLC 文件同步；独立审阅确认旧行默认版本 0、CR-20 哈希输入不变、`ReadRunEvents` 读取版本列，未发现具体阻断问题。

2026-12-15 追加执行闭环：新增 `ProcessDueTimerTransitions` 和 `ProcessPendingSignals`，Run 行与待处理 timer/signal 行在事务内锁定；事件由解释器按锁定快照的下一序号生成，使用 Run 固定的 FlowName/FlowVersion 经注入 resolver 解析；timer 标记、signal 消费、命令、C10 事件和 Run 快照在同一事务提交。PG16 集成测试验证 timer/signal 各自推进到终态、resolver 暂时失败会回滚领取且可重试、事件版本为 1、其它租户的 timer/signal 保持待处理。已有 timer 与 outbox 子进程崩溃测试覆盖数据库事务释放后的重试。

2026-12-15 追加服务启动验收：新增 `appspec.json` 与 bald 生成的 workflow-engine 入口/装配代码；`bald gen verify` 报告 15 个生成文件与 spec 同步，`bald convention check --fail-on-findings` 为 0 findings。构建后通过 gRPC health probe 得到 SERVING，收到 SIGTERM 后进程正常退出（0）；gRPC 请求日志可见。此服务目前只装配 gRPC server、健康和审计中间件，没有注册 workflow worker，也没有 tenant registration/scheduler。

2026-12-15 阶段收尾门禁（P0-CR-09 后及本轮 replay/resolver 改动后）：用户批准 bootstrap 生成树按需接入 bald 能力；全仓 race、PG16 集成、structure/dep/tenant/capability 检查、lint/build、bald 生成校验与 convention 检查通过。尚未接入 worker 的改动没有服务级运行验收。tenant-check 提示为既有 `ClaimTasks` 白名单说明；capability-lint 保留既有 `contract.revert_status.v2` 无补偿警告。

2026-12-15 继续推进：platform.NewWorkflowFlowResolver 已装配到 workflow runtime component，按 ExecContext tenant/workspace 和 Run 固定的 flow name/version 读取 cp.flow_versions，再经 CEL DSL 校验和 engine Compile；真实数据库 resolver 集成验证尚未运行。ReadRunEvents 检查连续 seq、prev_hash 链接与新格式 hash。新事件 hash 按 PostgreSQL jsonb 存储文本重算；历史 schema_version=0 的 payload 原字节未保留，只能检查 seq、prev_hash 链接和 hash 长度，不能声称重验旧 payload 哈希。另增共享加权租户选择器、迁移和 bald worker 生命周期组件；普通任务执行及 PG scheduler 集成测试仍未完成。

2026-12-16 P0.6/P0.8 原型推进：internal/sandbox/manager 新增基于 ExecContext 的租户归属、可信 ScanVerifier 校验、DenyAll 零值默认和资源默认/上限；未通过扫描、跨租户销毁、缺出站白名单均会在触达后端前拒绝。internal/sandbox/egressproxy 新增 CONNECT HTTPS 代理：每次调用校验 host-issued bearer、节点级 ExecContext 与其期限，精确比对租户/插件策略主机和端口；TLS 在代理终止后再以原 host 校验证书连接已锁定的公网 IP；阻断私网、环回、链路本地、共享地址、文档地址、转换地址、Azure 168.63.129.16 和其它特殊用途地址；请求/响应体限制、响应速率限制和拒绝优先审计均有实现。真实本地 HTTPS 上游集成测试通过，覆盖成功转发、代理凭证不泄漏、响应限制及审计；package race tests、lint、dep-check、structure-check 通过。

在临时 Ubuntu 24.04 ARM64 特权容器安装并校验官方 runsc release-20261207.4。先前使用 runsc -ignore-cgroups -network=none do 执行最小命令 10 次，观测 14–39ms、中位数 22ms，并确认沙箱内直连公网 IP 被拒绝。本轮新增 internal/sandbox/gvisor OCI 后端：按 tenant+instance 摘要隔离 bundle/runtime ID，生成只读 rootfs、独立 mount/pid/ipc/uts/network namespace、受限 /tmp tmpfs、RLIMIT_NOFILE 与 CPU/内存/PID OCI 配额，默认 deny-all；proxy-only 未配置代理网络 namespace 时 fail-closed；启动失败会删除 runtime 和 bundle。普通单测验证配置与回收；带 gvisor_integration 的真实 OCI lifecycle 测试在 Ubuntu 24.04 ARM64、runsc release-20261207.4 上通过 create/start/kill/delete，create+start 为 13.22ms。OrbStack 容器的 cgroup 委派不允许 runsc 管理 cgroup，因此 lifecycle 通过 -ignore-cgroups 运行，CPU/内存/PID 配额仅验证了配置内容，未证明内核实际执行资源限制；该数值也不是冷启动完整指标。真实 manager bald 装配、预热池、租户隔离压力与 Deno Code Node 仍缺，P0.6/P0.7 未完成。P0.8 的 bald 服务装配与策略/凭证存储、DLP、完整阻断矩阵仍未完成。

2026-12-16 P0.5 部分负载结果：增加 make workflow-load-test 与 test/chaos/workflow_load.sql。在一次性 PG16 tmpfs 容器中三轮创建并领取 100,000 Run/Task，每轮均确认 100,000 条恰好被领取且事务回滚；1000 条批次 Claim P95 中位数 36.185ms，吞吐估算中位数 40,052.1 tasks/s。测试报告 docs/p0-load-report.md 记录环境、算法及边界。只验证数据库 Claim 查询，不能作为完整调度 P95 或 worker 端到端正确率。

2026-12-16 更新验收状态：在独立 PostgreSQL 16 测试容器与 JetStream 容器上，执行 `make test-integration` 通过；覆盖新增 resolver 固定版本/RLS 和 JetStream 稳定消息 ID 去重。全仓 `make test`（race）、`make lint`、`make build`、`make structure-check dep-check tenant-isolation-check capability-lint` 与 `make bald-gen-check` 通过。tenant-check 提示 ClaimTasks 与 scheduler cp.tenants 调度元数据查询白名单；capability-lint 仍提示既有 `contract.revert_status.v2` 缺少 compensate。

此前版本的 P0.8 记录只描述了早期 CONNECT 透传草案，已被上方 2026-12-16 的 TLS 终止代理实现与实测结果取代。当前仍缺服务装配、长期凭证/策略存储、DLP、完整阻断矩阵及生产 OCI 沙箱接线。

2026-12-16 P0-CR-13 决议与实现：按 A1 §5.3 在 `wf.runs.execution_context` 持久化完整 Run 级上下文（含初始 BudgetLease）；迁移 0011 对历史 Run 保留 NULL，任务执行器遇到缺失/不完整/与行身份不符的快照时在 Broker 前拒绝。快照更新由触发器禁止；NodeID/Attempt 从当前任务派生，worker 的 TraceID/PolicyVer/DataClass 不再覆盖 Run 身份。PG16 `make test-integration`、execctx 与 engine 单测通过。预算实时扣减归 Broker 权威账本，快照只保留初始额度。Run 创建入口已补齐；生产 Broker 与 API 触发接线仍未完成。

2026-12-16 P0.9 前置适配器切片：按 A1 §10.4 将官方渠道逻辑放在 TypeScript SDK，而非 Go channel/feishu。新增纯函数 webhook 校验器，支持 URL challenge、event v2 envelope、Encrypt Key 签名验证、AES-CBC 解密与 JSON framing 提取、token 校验和 body 限制；消息转换支持文本、单聊/群聊、@bot、文件 key 与事件时间。事件验签失败 fail-closed。Deno 测试覆盖明文/加密 challenge、签名事件、错误 token、错误签名、畸形 JSON/时间、文本/文件消息映射和超限输入。Processor/去重/outbox、gateway-to-Plugin Host 接线、飞书消息标准化、文件下载、卡片 Signal、真实应用联调尚未完成；飞书测试应用凭证仍未配置。

2026-12-16 G2 工作流后端裁决：100k 完整负载正确性、C10 哈希链与快照回放均通过，但最佳突发配置（32 worker、scheduler reservation 1024）仅 1,220.3 tasks/s、调度 P95 3.585s；未达 3,000 tasks/s 与 200ms。reservation 256 为 1,169.1 tasks/s、P95 3.957s，确认仅降低调度锁频次不足以解决完整事务热路径。按 A1 §7.8 与用户授权按总体设计决策，D4 选用 Temporal 作为后续执行后端、D5 Workflow Port 升为强制边界，DSL/Interpreter/设计器契约保留。完整 G2 仍未通过：gVisor cgroup 资源效果、冷启动/预热与完整 Egress 阻断矩阵缺证；Temporal adapter 与部署恢复演练列入 P1。证据及取舍见 docs/changes/P0-G2-workflow-backend.md。

2026-12-16 P0 收尾增量：Feishu Encrypt Key 解包改为按明文帧偏移 16 的大端长度字段提取 JSON，避免随机前缀中的花括号影响边界；新增前缀含花括号的回归测试。gVisor 后端拒绝同租户同实例 ID 的重复创建，防止覆盖现有 bundle；runtime create 失败时尽力删除部分 runtime，并始终清理 bundle。`make test-deno`（含 Go Deno Host 集成）、gVisor/manager/egressproxy race 单测与 `make test-gvisor-containers` 通过；本次 runsc create+start 为 18.513ms。该生命周期运行不证明 cgroup 配额实际执行，也不包含预热命中额外开销；cgroup 执行、预热池、沙箱服务装配、完整 Egress 阻断矩阵和真实飞书链路仍未验收。

2026-12-16 P0.8 地址过滤补强：按 IANA IPv6 特殊用途地址登记补齐 NAT64（含本地翻译）、丢弃、OAM、基准测试与 SRv6 SID 等地址段拒绝规则；新增每类代表地址的代理解析拒绝用例，并覆盖旧表曾遗漏的 `2001:2::/48`。新增固定 IP 拨号单测，确认通过验证的 DNS 地址以字面量连接，且增加普通公网 IPv6 放行用例。这补强了地址分类与 DNS 锁定单测，不等价于完整 Egress 阻断矩阵、线上 DNS 重绑定集成、bald 服务装配或真实沙箱网络验收。

2026-12-16 P0.9 群聊触发规则：飞书 TypeScript 适配器新增群消息触发判定；私聊与 @bot 可直接触发，群消息仅在 @bot 或命中租户配置关键词时触发，空白关键词不会放宽策略。Deno 契约测试覆盖未提及群消息忽略、@bot、大小写不敏感关键词与私聊。Processor、durable 去重/outbox、gateway-to-Plugin Host 接线、文件/卡片链路和真实测试应用验收仍未完成。

2026-12-16 P0-CR-26 已接受并实施适配器切片：Webhook 保留为部署标准入站，本地开发新增飞书官方 Node SDK 1.78.0 长连接；长连接事件提取 `message.create_time`，并复用 Webhook 消息标准化与触发判定。启动等待首次握手、超时、终态错误和 AbortSignal 关闭均有封装；Makefile 将适配器纳入 Deno cache/check/lint/test。`make test-deno` 通过，包含 11 项 Deno 契约测试和 Go Deno Host race 集成测试。当前仍没有入口服务调用该适配器，也没有事件事务去重/outbox、真实测试应用联调；P0.9 未完成。

2026-12-16 P0.8 代理凭证切片：新增 host-only HMAC-SHA256 短期 bearer 签发/验签，将不可变 Node ExecContext、解析后的 egress policy 与最多 60 秒有效期绑定；验签后由代理注入可信执行上下文。密钥至少 32 字节，token 篡改、过期、缺上下文及超长有效期均 fail-closed。代理包 race 测试通过。此处尚未完成 key 管理、沙箱侧注入、bald HTTP 服务装配或完整出站矩阵。

2026-12-17 P0.9 Deno 入站接线：新增 Feishu 长连接入口，将触发事件转换为 events.v1.ChannelEvent，按可信绑定检查 tenant/workspace，并以内部 HMAC ExecContext 签名调用 channel-gateway gRPC。Go bald Component 负责启动、关闭并在子进程退出后重启 Deno Host。跨语言集成测试实际启动 Deno 客户端和 Go gRPC 服务，验证请求摘要、HMAC、ExecContext 恢复和 proto JSON 解码；make test-deno 通过，含 16 项 Deno 契约测试与 Go Deno 集成 race 测试。尚未用真实飞书凭证及应用完成端到端，也未证明 channel-gateway 整体重启/崩溃接管；Webhook HTTP Host、文件下载和一次性卡片 Signal 仍缺，P0.9 未完成。

2026-12-17 P0.9 adapter 生命周期恢复验收：新增 Go helper-process 测试，令 Deno 替身在报告 ready 后异常退出，确认 bald Component 收到失败、按重试间隔重新启动子进程，并在 Dispose 后停止重试。`go test ./internal/platform -run 'TestFeishuLongConnectionComponentRestartsAdapterAfterCrash|TestFeishuAdapterHelperProcess' -race -count=1 -timeout=30s` 通过。此证据覆盖 adapter 子进程监督，不覆盖 channel-gateway 整体进程重启、PostgreSQL outbox 跨进程接管或真实飞书应用联调。

2026-12-17 P0.8 Egress Proxy bald 装配骨架：AppSpec 新增独立 `egress-proxy` 角色和 `:9083` HTTP 契约，bald 生成对应命令、配置与角色装配；`go run ./cmd/lantai-egress-proxy doctor` 通过。`internal/platform/egress_proxy_component.go` 将 fail-closed CONNECT handler 纳入 bald 生命周期，显式密钥与从内部 RPC 密钥派生的 host token key 均要求至少 32 字节；证书文件由启动组件加载，按请求校验主机名与有效期。组件单测覆盖未就绪、释放后拒绝、弱密钥、空构建结果和依赖接线；全仓单测、vet、lint、结构/依赖/租户/Capability 门禁及 Bald 生成校验通过。当前仍是装配骨架：动态证书 broker、策略来源、生产审计错误通道、完整阻断矩阵和沙箱网络接线尚未完成。

2026-12-17 P0.9 Webhook Host 接线：新增 TS HTTP Host 处理飞书 challenge 与事件回调，限制请求体大小，验签/解密后复用同一标准化和群聊触发规则；只在 Go gateway 的 loopback 反向代理后监听。bald Component 按 `LANTAI_FEISHU_TRANSPORT` 管理 webhook 或 long_connection 子进程。Deno 测试 19/19 通过；真实 Deno Host 经 Go HTTP proxy 到 gRPC ingress 的 race 集成通过，确认事件在 ACK 前持久化，失败时返回 503。另修复 supervisor 与 Dispose 对 done channel 的并发访问。此项完成 Webhook Host 接线，不代表真实飞书平台联调、整个 gateway 重启接管、文件下载或卡片 Signal 已验收。

2026-12-18 P0.9 文件附件切片验收：按 P0-CR-30 增加 `ch.file_downloads` 与 outbox `ready_at` 闸门，飞书原始 `file_key` 只保留在租户隔离的下载任务中；Deno 资源服务通过 loopback 流式取官方 SDK 文件，Go worker 负责租约、重试、大小/hash 校验、S3 对象引用和终态放行。PG16 + JetStream 集成测试覆盖多附件等待、永久失败按无附件投递、租约 fencing 与 payload 不泄漏渠道 key；全仓 race、Deno Host 集成、lint、build、结构/依赖/租户隔离门禁通过。真实飞书应用凭证、真实 S3/Vault 联调和卡片一次性 Signal 仍未完成。


2026-12-16 P0-CR-27：新增 migration 0012（ch.trigger_outbox、wf.trigger_inbox 与 tenant RLS）、channel gateway 事件校验/身份映射/持久化、inbox 与 outbox 同事务写入、按租户 SKIP LOCKED 重试 worker、租约 fencing、平台 Trigger RPC、绑定请求内容的 HMAC ExecContext、receipt 与 PG 原型 Run 同事务提交、稳定 DSL Trigger 视图、CEL 条件求值和 bald 装配入口。PG16 + JetStream `make test-containers` 通过，覆盖 inbox/outbox 持久化与投递、匹配时只创建一个 Run、重复 RPC 返回同一 Run、布尔默认值 false 时不创建 Run、Run 创建失败时 receipt 回滚、RPC 提交后模拟响应丢失并由替代 worker 重投且不重复建 Run、跨租户隔离、workspace ExecContext 恢复及旧租约 fencing。Worker 的领取条件按 tenant 限定，事件 workspace 在调用 Trigger RPC 前恢复并由触发器查询限定。全仓 race、结构/依赖/租户/manifest 检查、lint、build、Deno 与 bald 生成校验通过。该 PostgreSQL Run 路径仅属 P0 原型；Temporal Workflow Port 与 adapter 是 P1 生产切换，部署和恢复门禁完成前不得将当前 Trigger 路径视作生产就绪。仍缺完整服务进程重启接管及 channel-gateway Node 长连接到 Go 持久入口的验收；P0.9 未完成。


2026-12-16 P0.9 运行时装配增量：channel-gateway 已成为 appspec/bald 独立角色，启动时装配持久化 ingress、连接 workflow-engine Trigger RPC 并自动运行 outbox 投递循环；loopback 明文与远端 TLS 选路有单测。Node 长连接/Webhook Host 到 gRPC 的生产接线、进程重启接管验收、文件下载与真实飞书应用联调仍待完成。A1 要求卡片回调携带一次性签名令牌，但当前 CardAction proto 未定义令牌字段或消费流程；在按 A5 补齐契约前，不能安全将卡片回调转为 Signal。

2026-12-17 P0-CR-29 后续验收：PG16 + JetStream `make test-containers` 通过。channel-gateway 进程崩溃测试确认首个进程在 Trigger 事务提交后被杀，替代进程重领 outbox 并复用同一 Run receipt，最终只持久化一个 Run。测试还暴露了后台 worker 从 Bald `Component.Start` 钩子 context 派生生命周期 context 的问题，现改为独立 context 并由 `Dispose` 取消；该语义在 Bald v0.82.2 与 v0.83.0 间未变化，因此按 Lantai 生命周期使用问题修复，没有向 Bald 提交缺陷 issue。全仓 race、lint、结构/依赖/租户隔离、capability 检查和 Bald 生成物校验通过。P0.9 仍缺真实飞书联调、文件下载和卡片一次性令牌 Signal；channel-gateway 的 PostgreSQL Trigger 路径仅是 P0 原型，生产 Temporal 接入属于 P1。

2026-12-19 P1 混合执行路由：增加 `LANTAI_WORKFLOW_BACKEND=mixed`，同一 workflow-runtime 可同时启动 PG Worker 与 Temporal Worker。Run 创建时通过 `StartRequest.execution_backend` 或 Trigger `config.execution_backend` 固定执行后端，绑定写入租户隔离的 `wf.run_backends`；后续 Signal/Cancel/Query 使用该绑定，未绑定的历史 Run 兼容为 PostgreSQL。短流程可继续走 PG，高等待/外部回调流程可单独选择 Temporal；单个 Run 生命周期内不允许切换后端。


2026-12-19 P1 混合运行验收：在一次性 PG16、JetStream、Temporal PostgreSQL 和 Temporal 容器中，单个测试进程同时启动 PG Worker 与 Temporal Worker；一条 PG Run 和一条 Temporal Run 均成功完成，wf.run_backends 绑定及 Query 路由正确。两条等待中的 Run 在同时停止并重启两套 Worker 后均恢复完成，证明 PG timer 与 Temporal 历史均可接管。100 个交替路由 Run（PG 50、Temporal 50）端到端排空 5.761s，启动 136.08 Run/s，单能力转移口径 17.36 tasks/s；报告见 docs/measurements/p0/mixed-workflow-runtime-100-20261219.json。该混合吞吐用于部署形态参考，不能替代单后端容量上限测试。

2026-12-20 P1 混合运行真实进程验收：新增 `workflow_engine_process` 集成测试和 `workflow-engine-process-containers` 入口，实际编译并由 `appspec.json`/Bald 启动 `lantai-workflow-engine`。Bald v0.85.1 修复 `WORKFLOW_ENGINE_*` 严格契约预加载后，测试通过签名 Trigger gRPC 为同一事件创建 PostgreSQL 与 Temporal 两条 Run，重复事件返回同一组 Run，`wf.run_backends` 各绑定一次；在两条等待中的 Run 期间停止并重启完整 workflow-engine 进程后，两条 Run 均恢复到 `Succeeded`。由于当前仓库还没有生产 Capability Broker 的完整 bootstrap 装配，验收显式使用 `WORKFLOW_ENGINE_ACCEPTANCE_BROKER=unavailable`，能力调用仍保持 fail-closed；默认环境不提供该开关时 Temporal/mixed 启动继续拒绝缺失 Broker。全仓 race、lint、结构/依赖/租户隔离、Capability 门禁和 Bald 生成校验通过。
