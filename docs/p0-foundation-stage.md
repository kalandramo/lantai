# P0 底座与事务验收阶段

日期：2026-12-15。基线：cdf573c。依据：A1 总设计、B1 P0.0/P0.3/P0.4、B2 G1、C15 与已接受的 CR-09 至 CR-24。

## 本阶段交付

1. 核对已有决议，登记尚未裁决的契约冲突；不把旧文档中的“等待 Q1/Q2”重新作为前置审批。
2. 通过 appspec 与 bald Provider 启动最小 workflow-engine 服务，验证健康检查、逆序停机、审计和租户注册；生成物只由生成器维护。
3. 给现有事务应用器补齐生产可用的事务入口和真实 PostgreSQL 16 集成验收：提交、回滚、乐观锁冲突、重复输入、租户隔离、连接中断恢复。测试数据库不可达必须失败，不能 Skip。
4. CI 执行同一套验收，记录 G1 缺项和后续 B3/B4 工作。

本阶段不宣称 G1 全包冻结或 G2 通过；worker 完整调度、CEL、沙箱、飞书、10 万 Run 压测仍按原路线图推进。

## A5 变更提案（待确认，不是已接受决议）

| 编号 | 级别 | 冲突与拟议处理 | 影响与回退 |
|---|---|---|---|
| P0-CR-01 | L3 | CR-16 记录的 approve/reject/fail 与 A1 §7.7、C15 F10、C5 enum（escalate/reject/manual）不一致。按上位规则已删除 approve 路径；仍需裁决 escalate/manual 的运行语义，以及已发布 FlowVersion 的兼容策略。候选语义：reject 产生拒绝结果；manual 保留待办并通知人工接管；escalate 转交指定升级人，均不得自动批准。 | 已禁用 approve；escalate/manual 暂不能通过 engine Compile。需确定语义及旧运行兼容方案后再实现；不原地改写已发布 FlowVersion。 |
| P0-CR-02 | L2 | C4/C6 缺少 CR-24 已实现的 pending 占位状态。拟明确 pending 由引擎事务创建，Broker 原子领取为 in_flight；仅成功结果可复用，outcome_unknown 不自动重试。 | 明确状态所有权，不在本阶段假造完整 Broker；兼容新增状态，回退须停派发后处理 pending。 |
| P0-CR-03 | L2 | C15 指定 internal/bootstrap 为 bald owned 生成物，同时声称只有 platform 可 import appkit。拟允许生成器维护的 bootstrap 和纯装配 cmd import bald 装配 API，业务域仍禁止。业务 Provider 适配器一律放 platform。 | 不改变业务域依赖方向；若生成器支持不泄露 appkit 的入口，则优先无需例外的布局。 |
| P0-CR-04 | L3 | A1 插件生命周期方法与 C7 三个 RPC 不一致。拟保留三 RPC 为当前线协议，其余生命周期由宿主内部编排；若需要新增 RPC，单独定协议版本。 | 本阶段不实现插件宿主，确认后更新对应章节；不预留 proto 字段。 |
| P0-CR-05 | L3 | C5 wait.until 写时间表达式，CR-15 和实现注释提到 CEL 复评。拟维持 CR-15 的显式不支持，本阶段不扩展 until，待 B3 明确时间/条件二者之一及唤醒来源后实现。 | 不改变现有行为，仅登记决策依赖。 |
| P0-CR-06 | L2 | A1 §7.5 要求持久状态恢复/事件回放；B2 C10 的事件目录与解释器 `EventKind`、`eventPayload` 字段不一致。拟以被批准的一份目录为唯一 canonical contract，统一解释器事件、持久化 payload、Schema 和回放测试；未裁决前不实现回放。 | 可能影响已写入的 `wf.run_events`。需定义 schema/version 兼容与历史数据重放规则后再迁移。 |
| P0-CR-07 | L2 | A1 要求 timer/outbox 调度恢复，而 AGENTS.md/C15 F8 只豁免 `ClaimTasks` 跨租户读取。采用逐租户调度 API：查询从 `ExecContext` 取 tenant_id，并受 RLS 保护，不扩大白名单。已实现 outbox 的租户内领取/投递原语；平台仍需定义可靠、公平地产生逐租户 scheduler context 的机制。 | 当前无表或白名单变更；timer 消费和平台级租户任务分配仍待实现。 |

CR-01 中 `approve` 的优先级冲突按 A1 §7.7、C15 F10 和仓库 AGENTS.md 的上位约束裁决：超时动作不得自动批准，现已从 compiler/interpreter 路径移除。CR-16 的旧实现记录不再授权 `approve`。`escalate`/`manual` 当前虽通过 DSL 静态枚举，但 engine Compile 会显式报未知 action；这是待裁决语义的编译期限制，必须在发布前统一 DSL 检查与编译行为。已发布流程的兼容策略也仍待裁决。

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

新增逐租户 timer 到期处理原语 `ProcessDueTimers`：在 `ExecContext` tenant 下用 `FOR UPDATE SKIP LOCKED` 锁定到期 timer，回调与 `fired_at` 更新位于同一事务；PG16 集成测试验证回调失败时 timer 标记和回调数据库写入一起回滚、跨租户不可见、并发 worker 跳过锁定行。它尚未绑定解释器 timer 事件与 Run 状态迁移，也没有完整 worker 崩溃接管测试。

timer 原语追加进程崩溃注入：PG16 race 集成测试通过。子进程在 timer 回调已写入 outbox、仍持有 timer 事务时退出；父进程确认 timer 仍待处理且回调写入已回滚，随后重试并在同一事务提交 fired 标记和 outbox 写入。该证据只覆盖 timer 回调原语，不代表完整 workflow worker 的任务执行、解释器推进和租约接管已通过进程崩溃验收。

本阶段已证明持久化命令写入和事务回滚，并实现 outbox 租户内至少一次发布及 timer 租户内领取/事务回调原语。但 signal 匹配/消费入口、timer 到解释器的状态推进、平台级租户公平调度和事件日志回放仍未完成，因此不能据此宣称 B3 调度闭环完成。

## 后续门槛

P0-CR-06 的具体差异：A1 §7.5 要求从持久状态/事件恢复工作流；B2 C10 定义的事件名与 payload 字段和当前解释器事件不同，且当前部分 `eventPayload` 会丢弃 `node_id`、`attempt`。统一事件目录和 schema 之前，无法可靠实现事件回放。P0-CR-07 则明确了全局调度查询与当前 tenant-isolation 白名单的冲突。两项均按 AGENTS.md 的 A5 流程待裁决。

### A5 裁决依据与实现影响

CR-06 的代码/文档差异已核对到具体字段：C10 使用 `run.created`，解释器使用 `run.started`；C10 要求节点事件含 `node_id`、`iteration_key`、`attempt`，当前 `node.succeeded` 只持久化输出、`node.failed` 只持久化错误；C10 的 `timer.fired` 记录 `kind`，当前只记录 `timer_id`；C10 的 signal payload 使用 `name`，当前使用 `signal_name` 并额外写入 `signal_id`、`payload`。解释器另有 `run.cancelled`、`task.completed`，C10 当前目录没有对应映射。仓库目前也没有 `schemas/events/` 下的事件 Schema 文件。推荐由 C10 作持久事件契约，补齐 Schema，并在 interpreter 与持久化边界做显式映射；旧事件必须保留原字节与原语义，先盘点已写数据，再确定按版本读取或一次性兼容规则，不能直接重写哈希链。

CR-07 已有的底层依据是 `cp.tenants` 有 `active/suspended/deleted` 状态，且平台管理员可读全表；A1 要求按租户加权轮转，AGENTS/C15 只允许 `ClaimTasks` 执行跨租户工作表领取。推荐平台层只从租户注册表取得候选 tenant ID，再为每个 tenant 构造 `ExecContext`，timer/outbox/signal/workflow 查询始终按 tenant_id 并受 RLS 保护。多副本之间如何共享公平轮转位置、租户权重由何处配置，仍需随裁决明确；不得借此给 `wf.*` 增加新的跨租户扫描。

### B3 SRS 对照

| B1 SRS / A1 P0 项 | 当前证据 | 状态 |
|---|---|---|
| FR-WF-02 DSL 发布静态校验 | `internal/workflow/dsl/check_test.go`、`internal/workflow/engine/compile_test.go` | 已有实现与样例测试；尚未对照完整 D4 校验用例集 |
| FR-WF-03 纯函数解释器 | internal/workflow/interpreter 无 IO；TestReplayIsByteDeterministic 与 FuzzReplayIsByteDeterministic | fuzz 针对 demo flow 的合法事件路径，检查分支、时间变化、重放输出一致和输入不变（本次 3 秒运行 312,442 次）。这不是任意事件序列的全状态机属性证明；生产持久事件的解码/回放仍因 P0-CR-06 未完成 |
| FR-WF-04 状态与后续任务/定时器/outbox 同事务 | `ApplyTransition`、`ApplyTaskTransition`；PG16 回滚、断连与竞争集成测试 | 应用命令原子性已证；outbox 后续发布具备事务锁和至少一次重试；完整 worker 执行循环及事务内重算未证 |
| FR-WF-05 任务租约、心跳、过期接管 | `task_lease.go`；PG16 竞争、续租 fencing、过期重领测试 | 已证 |
| FR-WF-08 wait 时间/信号持久化并在重启后恢复 | 表结构与 Interpreter 命令存在；ReceiveSignal 租户内幂等写入；timer 到期领取/回调/标记具备逐租户事务原语；outbox 逐租户发布可重试；缺 timer 到解释器状态推进、signal 匹配消费、重启后的事件恢复 | 未完成 |
| P0.5 / NFR-PERF-02 崩溃注入、100k Run、调度 P95 | 当前无 workflow benchmark/load harness；已有断连事务测试，不等同进程崩溃与规模测量 | 未完成 |

因此本阶段完成的是事务与任务租约纵向切片。B3 的完整验收还需要补齐 wait/signal/timer/outbox 执行循环、故障接管、规模测试，以及 D3/D4/D5 对应的可执行方案和数据；不能将单次 `make test-integration` 通过外推为这些项目已通过。

B3 下一阶段应先解决 P0-CR-01、P0-CR-06 与 P0-CR-07，再把 `ProcessDueTimers` 接到已裁决的解释器事件和 Run 事务，补齐 signal 匹配/消费、回放入口及平台公平调度闭环；outbox 发布和 timer 到期领取原语已有租户内实现。随后用 PG16 故障注入验收完整执行循环。G1 仍须逐项证明：proto、DSL 合法/非法样例一致性、场景 A 四个能力、OpenAPI 校验与 mock、事件 Schema 与样例。飞书事实表必须在 P0.9 前核验。G2 另需规模数据、沙箱冷启动和出站代理数据。
