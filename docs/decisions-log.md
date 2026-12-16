| 日期 | 编号 | 决策 | 决策人 | 影响文档 |
| --- | --- | --- | --- | --- |
| 2026-12-05 | Q1 | 采用 bald 作为服务装配底座（ADR-11 转为已接受） | kalandramo | C15 §8, C2 |
| 2026-12-05 | Q2 | 数据访问分两条路径，共用同一租户闸门（ADR-12 转为已接受） | kalandramo | C2, C4 |
| 2026-12-05 | Q3 | 已于对话开头提供 bald convention overview；细节核对见待办 | kalandramo | D1，待出项目自定义卡 |
| 2026-12-05 | CR-01 | run_events 主键改为 (run_id, seq, created_at) | kalandramo | C4 §2.2, ADR-15 |
| 2026-12-05 | CR-02 | tasks、node_executions、timers 增加 iteration_key | kalandramo | C4 §2.3-2.5 |
| 2026-12-05 | CR-03 | DSL 禁止隐式顺序流转，非终止节点必须显式 next | kalandramo | C5 §4, E007 |
| 2026-12-05 | CR-04 | ClaimTasks 作为 tenant-isolation 唯一白名单例外 | kalandramo | C4 §2.4, C15 F8 |
| 2026-12-05 | CR-05 | 新增 schema ch（inbound_events、identity_bindings） | kalandramo | C10, migrations/0004 |
| 2026-12-05 | CR-06 | 审计链按租户分链，chain_heads 行锁串行化 | kalandramo | C10 §4.2, migrations/0003 |
| 2026-12-05 | CR-07 | triggers[].start 定义入口节点；缺省回退 nodes[0] 并报 W005，批准后升为 E002 | kalandramo | C5 §4/§5, E002, flow.schema.json |
| 2026-12-05 | 版本订正 | ADR-11 锁定对象订正为 bald/pkg v0.18.0（原写 v0.63.0 系误记根模块号）；bald 为多模块仓库 | kalandramo | ADR-11, C15 §1/§8, go.mod |
| 2026-12-05 | ADR-17 | 拒绝引入第三方工作流引擎（jeeflow-go 等）；其审批语义作为 C5 增补的设计参考 | kalandramo | C5, ADR-17 |
| 2026-12-05 | 冲突裁决 | 架构文档 §16.1、§9 与 C15、B2 冲突时，以 C15、B2 为准 | kalandramo | 全部 |
| 2026-12-05 | 5 项不一致 | 首批渠道仅飞书；仅 PostgreSQL；§7.2 示例补 next；总览"34 份"改 38 份 | kalandramo | 架构文档, 总览 |
| 2026-12-05 | 项目对外名称 | 使用 lantai（兰台），"太极"作为内部代号不再使用；module path 已是 github.com/kalandramo/lantai | kalandramo | 全部 |
| 2026-12-05 | CR-08 | proto/audit/v1 的 go_package 由 internal/audit/eventsv1 改为 internal/audit/auditv1；M0 前变更，本次 PR 的 buf breaking 预期报红一次 | kalandramo | proto/audit/v1, buf.gen.yaml | 
| 2026-12-05 | 批次1修正 | CI go 版本跟随 go.mod；forbidigo 的 time.Now 收窄到 interpreter；buf 生成改 paths=import+module=；C15 §5.1/F7 同步实际 execctx 签名；capability 包名定为 broker；补 F16 | kalandramo | lint.yml, test.yml, .golangci.yml, buf.gen.yaml, C15 §1/§3/§5.1 |
| 2026-12-05 | 批次1修正-2 | buf 远程插件锁版本（protocolbuffers/go v1.36.6、grpc/go v1.5.1）；.pb.go 生成物入库；contract-check 断言 proto 生成与 go.mod/go.sum 零差异 | kalandramo | buf.gen.yaml, contract-check.yml, go.mod |
| 2026-12-06 | 批次1修正-3 | golangci-lint-action 升至 v8（v6 不支持 golangci-lint v2）；contract-check 显式安装 buf CLI（setup_only），buf 各命令改为显式调用 | kalandramo | lint.yml, contract-check.yml | 
| 2026-12-06 | 批次1修正-4 | golangci-lint 统一为 v2.15.0，CI 以 install-mode: goinstall 用 go.mod 工具链编译（预编译包由 Go 1.25 构建，无法分析 go 1.27.1 目标）；本地与 CI 版本必须一致，升级时两边同一提交改 | kalandramo | lint.yml, Makefile | 
| 2026-12-06 | 批次1收口 | lint / test / contract-check 三条 CI 于 main 手动触发全绿，批次 1 正式收口；下一批次为 B3 批次 2 internal/workflow/interpreter | kalandramo | — |
| 2026-12-06 | CR-09 | interpreter 纯函数契约由 Next(state,event,flowVersion) -> []Command 明确为 Next(state,event,flowIR) -> Transition{State,Commands}；状态必须显式返回，禁止引擎从命令反推状态 | kalandramo | B3, C15 F1, internal/workflow/interpreter | 
| 2026-12-06 | CR-10 | interpreter 不注入 Clock；所有转换时间只取自已持久化事件的 occurred_at，重试 deadline/timer 均由该时间确定性推导 | kalandramo | B3, C15 F1/F3, wf.run_events | 
| 2026-12-06 | CR-11 | interpreter 使用独立规范化 Flow IR，禁止直接依赖 DSL、execctx、store 与 CEL；DSL→IR 和表达式求值器由 engine 适配 | kalandramo | B3, C15 §4, depmatrix.yaml | 
| 2026-12-06 | CR-12 | retry.max 统一定义为总尝试次数（包含首次）；同一节点各次重试使用相同 idempotency key；有副作用节点遇到 outcome_unknown 不自动重试 | kalandramo | C5 retry, B3, interpreter |
| 2026-12-06 | 批次2-compile | DSL→IR 适配器落在 internal/workflow/engine/compile.go，本段仅转换 capability/switch/end/fail；其余类型报 ErrUnsupportedNodeType；version 取发布计数而非 metadata.version；duration 的 d（天）单独解析；depmatrix 为 workflow/engine 增加 workflow/dsl 依赖 | kalandramo | B3, C15 §4, depmatrix.yaml, workflow/engine |
| 2026-12-06 | CR-13 | State 增加 PendingTimerKind（retry/wait/sla_due/sla_escalate）区分定时器语义；onTimerFired 按此分派 | kalandramo | B3, interpreter, C4 wf.timers | 
| 2026-12-06 | CR-14 | 人工任务与定时器 ID 在解释器内为确定性字符串键（ht:<run>:<node>:<attempt> 等），引擎以 uuid.NewSHA1 映射为 uuid 主键；解释器不生成随机数 | kalandramo | B3, C15 F1, interpreter, engine | 
| 2026-12-06 | CR-15 | wait.until 延后到批次 3（需 cel-go 复评）；本段 Compile 遇 until 报 ErrUnsupportedNodeType | kalandramo | B3, C5 §5 wait | 
| 2026-12-06 | CR-16 | human_task SLA 语义：有 escalate_to 时 due 时刻先升级、再等一个 due 窗口后执行 on_timeout.action；无 escalate_to 时 due 时刻直接执行 action；action 缺省 fail；approve/reject 产出 {"approved":bool,"by":"timeout"} | kalandramo | C5 §5.4, interpreter | 
| 2026-12-06 | CR-17 | wf.timers.kind CHECK 增加 retry（迁移 0005） | kalandramo | C4 §2.5, migrations/0005 | 
| 2026-12-06 | 批次2-human_wait | interpreter 新增 human_task / wait 节点、task.completed / signal.received 事件、CreateHumanTask / EscalateHumanTask / CloseHumanTask / ConsumeSignal 命令；engine compile 同步 | kalandramo | B3, interpreter, engine |
| 2026-12-07 | CR-18 | 引擎负责解释器小写状态与 wf.runs.state / wf.node_executions.state 首字母大写取值之间的映射；解释器与 DSL 不感知数据库拼写 | kalandramo | C4 §2.5, engine/apply.go | 
| 2026-12-07 | CR-19 | 节点输出不写 wf.node_executions（该表无 output 列），只存于 wf.runs.context 的 State 快照 | kalandramo | C4 §2.5, engine/apply.go | 
| 2026-12-07 | CR-20 | wf.run_events 哈希链定义为 sha256(prev_hash‖seq‖type‖payload)，无前驱时 prev_hash 为 32 字节零值；改动算法属 A5 L3 | kalandramo | C4 §2.5, engine/apply.go | 
| 2026-12-07 | CR-21 | 解释器的确定性字符串键由引擎派生为 UUIDv8（sha256 over 固定命名空间），不引入 google/uuid；命名空间变更属 A5 L3 | kalandramo | C15 F1, engine/ids.go | 
| 2026-12-07 | CR-22 | PublishOutbox.Key 并入 payload 信封 {"key","data"}，因 wf.outbox 无 key 列 | kalandramo | C4 §2.5, engine/apply.go | 
| 2026-12-07 | CR-23 | wf.runs.version 作乐观锁，Apply 带 expectedVersion；冲突返回 ErrConcurrentUpdate，调用方重读并重放整条事件，Apply 的时间戳参数 at 取自事件 OccurredAt，引擎不读系统时钟 | kalandramo | C4 §2.5, engine/apply.go | 
| 2026-12-07 | CR-24 | InvokeCapability 在同一事务三写：capability_invocations（幂等占位）、tasks（派发）、outbox（可观测） | kalandramo | C15 F3, engine/apply.go |
| 2026-12-15 | CR-01 优先级裁决 | human_task 超时不得自动 approve；manual 保留人工任务与 waiting 状态；escalate 转交升级目标并等待一个额外 due 窗口，之后保留人工等待且停止计时；已发布 FlowVersion 保持按版本冻结 | 规则层级（A1 > C15 > ADR > 具体契约），用户接受 A5 建议 | A1 §7.7, C5 §5.4, C15 F10, AGENTS.md, P0-CR-01 |
| 2026-12-15 | timer 回调同事务消费顺序 | ProcessDueTimers 在事务回调前标记当前 timer fired；若回调应用解释器命令并取消/删除该 timer，仍可提交；回调失败或进程崩溃会回滚标记与所有回调写入 | PG16 集成测试复现回调删除当前锁定行 | engine/timer.go, engine/timer_integration_test.go |
| 2026-12-15 | P0 A5 CR-01/03/06/07/08 | 接受阶段文档列出的全部建议：escalate 由 SLA 到期升级到 escalate_to 并再等一个 due 窗口；已发布 FlowVersion 语义按版本冻结；bald 生成的 internal/bootstrap 仅获 appkit 装配包窄例外；C10 是新持久事件的 canonical 格式，旧事件按版本读取且不改写哈希链；调度候选来自 active cp.tenants，多副本轮转/权重放共享存储并逐租户构造 ExecContext；escalate_to 可省略，缺省/空值均表示不升级 | kalandramo（用户明确接受全部建议） | P0 阶段文档、C5、C15、C10、依赖矩阵与调度实现 |
| 2026-12-15 | P0-CR-09 | bald 生成器拥有的 `internal/bootstrap` 可按需接入任意 bald 能力；必要时允许在 bald 实现所需能力并更新依赖。授权仅限 bootstrap 生成装配树，不改变业务域与 execctx 的 bald 依赖边界 | kalandramo（用户明确授权） | P0 阶段文档、C15 §8、tools/depcheck/depmatrix.yaml |
| 2026-12-16 | P0-CR-13 | bald ADR-0009 已将 pkg/ 物理迁入根模块；Lantai 配套升级到 bald v0.82.2 与 CLI v0.27.0。迁移 appkit/contextx/mech/middleware API，删除重叠旧子模块依赖并更新护栏；不吸收 bald 未提交工作区改动 | kalandramo（用户确认结构已定并授权升级） | go.mod、tools/bald-cli-version、生成装配、C15、ADR-11/12 |
| 2026-12-15 | P0-CR-10 | 按 A1 §16.3 允许 platform scheduler 读取 cp.tenants 调度元数据并在每个租户行持久化 smooth weighted round-robin 当前权重；scheduler_weight 1–1000、默认 1；锁定 active 租户候选行的短事务内更新权重，业务查询仍逐租户并受 RLS 保护 | kalandramo（用户要求按 A1 总体设计推进并授权细节决策） | AGENTS.md §1.8、C15 F8、B2 §3、migration 0009、internal/platform、tenantcheck |
| 2026-12-15 | P0-CR-11 | bald 生成的 bootstrap 允许依赖 internal/platform 的组件装配 API，以便把 platform-owned worker 生命周期纳入 AppSpec；bootstrap 不承载业务规则，platform 不反向依赖 bootstrap | kalandramo（用户要求按 A1 总体设计推进并授权细节决策） | C15 §4/§8、tools/depcheck/depmatrix.yaml、internal/bootstrap/custom.go |
| 2026-12-15 | P0-CR-12 | 生成器 CLI 与 Go 框架模块统一固定在 v0.18.0；CLI v0.18.1 生成的 pkg/appkit/api 在项目固定的 bald/pkg v0.18.0 中不存在，且 v0.18.1 模块版本在当前环境不可获取。恢复 v0.18.0 生成物以保证可编译且可复现 | kalandramo（授权实现细节后按一致性决策） | tools/bald-cli-version、appspec.manifest.json、internal/bootstrap/assemble.gen.go |
| 2026-12-16 | P0-CR-13 | 按 A1 §5.3 为 wf.runs 增加不可变 execution_context 快照，固化 Run 启动身份与初始 BudgetLease；历史 Run 不伪造上下文并在 Broker 前 fail-closed；NodeID/Attempt 随任务派生，实时预算由 Broker 权威账本维护 | kalandramo（用户授权按 A1 总体设计裁量细节） | migration 0011、B2 C4、execctx、workflow/engine |
| 2026-12-16 | G2 / CR-25 | PG 工作流后端未达标：完整 100k 负载正确性通过，但最高实测 1,220.3 tasks/s、调度 P95 3.585s，低于 3,000 tasks/s / 200ms；按 A1 §7.8 切换 D4 为 Temporal，D5 Workflow Port 成为强制边界，DSL 与 Interpreter 保持不变，Temporal adapter/部署验收列入 P1 | kalandramo（用户授权按总体设计推进并由架构师决策细节） | A1 §3/§7.8、B2 D4/D5、P0-G2-workflow-backend.md、p0-load-report.md |
