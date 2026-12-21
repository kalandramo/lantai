# A5 变更单 P1-CR-34：Broker 预算扣减与幂等恢复契约

状态：已决定但未完成。级别：L2。决策人：用户授权 Codex 裁量（2026-12-21）。

## 冲突与运行证据

[P0-CR-13](P0-CR-13-run-execution-context.md) 的验收第 3 项要求成功、失败和 outcome_unknown 路径均不重复扣预算，重试沿用原策略与幂等键。[C6 调用序列](../b2-lower-contracts.md) 第 5 节把预算扣减放在输入校验、限流、幂等查询之前，尚未规定预算端口怎样识别重复请求。

internal/capability/broker/service.go 的 Service.Invoke 每次先调用 Budget.Consume(ctx, timeout)，随后才调用 Ledger.Acquire。预算接口没有能力引用、输入指纹或幂等键，不能直接按调用参数区分同一节点中的不同能力请求。当前只有测试预算端口，没有生产预算实现。

2026-12-20 运行现有测试通过，命令为：

    go test ./internal/capability/broker -run '^TestServiceInvokesWithPinnedContextAndReturnsVerifiedIdempotentResult$' -count=1 -v

该测试对同一命令、输入和幂等键调用两次，断言 Provider 调用一次、预算端口调用两次。它证明了调用顺序和次数，没有证明真实余额扣了两次，也没有证明生产端口能够防止重复扣减。不能把该测试绿灯当作 P0-CR-13 预算验收通过。

上轮未提交的 0012_capability_broker 迁移与已提交的 0012_ch_trigger_outbox 重号。两份 Broker 草稿已移至被忽略的 .dev/drafts/capability-broker/，不再进入 migrate up 的目录。后续迁移使用当时最新版本之后的空闲编号，当前最新版本为 0016。

## 决议

1. 保留 C6 的调用顺序，预算端口改为支持持久化去重的扣减操作。每个逻辑调用只扣一次调用次数和预留时间。相同调用的失败重试、outcome_unknown 恢复与成功结果回读均复用该扣减记录。每次请求仍重新鉴权，并写审计。
2. 扩展内部预算端口参数，显式携带能力引用、稳定调用标识和输入指纹。租户、Run、节点和固定策略版本全部从 ExecContext 读取。预算扣减复用 Broker 调用方提供的稳定幂等键；interpreter 默认以 RunID/NodeID 生成，重试不包含 Attempt。调用方省略 key 时，预算端口使用 RunID/NodeID/能力引用构成内部预算键，Provider 仍收到原空 key。同一节点存在多个相同能力的逻辑调用时，调用方必须提供不同且跨重试稳定的键。内部预算键不构成重试非幂等 command 的授权。
3. 同一扣减标识绑定首次请求的能力、输入指纹与执行身份。发生不匹配时拒绝，不得取回其他请求的扣减记录。无 Provider 幂等键的调用也需要稳定的内部扣减标识，该标识不构成允许重试非幂等 command 的授权。
4. 余额更新和扣减记录插入使用同一个逐租户事务。余额来自持久化的 Run 初始租约，不能在重启或重试时用调用方快照重置。预算不足时不得留下成功扣减记录。扣减后发生输入、限流或 Provider 失败不自动退款，沿用 C6 先扣后调用的顺序。
5. 幂等记录持久化输入绑定、租约截止时间和 fencing token。只有目标 Provider 提供对应的幂等保证时，过期命令调用才允许接管，并原样传递 Provider key。旧 token 不能提交新持有者的结果。历史记录缺少绑定或结果不符合 Schema 时拒绝自动重放。
6. 新表和列先完成字段级规格、RLS 与迁移验收，再启用运行时接线。生产策略解析和审批证据来源另按既有架构补齐。缺少端口时继续拒绝启动或调用。全部依赖和进程验收通过后再移除 acceptance Broker 开关。

该方案同时满足 C6 的调用顺序和 P0-CR-13 的重试不重复扣减要求。每次 Invoke 直接递减余额会让成功缓存回读因余额耗尽而失败；把预算移到 Provider 之后则改变 C6 顺序，且无法保证调用前的预算约束。

## 影响与回退

影响包括 Broker 内部预算接口及测试、platform 的 PostgreSQL 端口与生命周期接线、预算与调用记录迁移，以及规格和验收文档。公共 broker.Broker 接口和已发布 CapabilityManifest 不变，依赖矩阵不增加允许边。

生产装配仍未完成。本变更单不把缺失的鉴权、限流、Provider 或审计实现认定为已支持，不将拒绝所有请求的占位实现称为生产 Broker。

上线先迁移、后启用 worker。回退时停止领取能力任务并关闭新增装配，保留预算和幂等记录，避免丢失外部副作用的恢复依据。不得通过删除账本或重新初始化余额回退。

## 批准后的验收

下表是完整验收目标。目前只有下列明确标记为已实现并验证的项目通过；其余保持未验证或计划中。

| 场景 | 通过标准 |
| --- | --- |
| Broker 单元重复调用 | 已实现并验证：同一调用使用相同 key、输入 hash、能力引用和正 timeout 生成预算扣减请求；Broker 单元测试通过。真实余额行为见下一行。 |
| PG 持久账本并发重复扣减 | 已实现并验证：一次性 PG16 空库迁移到 0017 后，带 race detector 的集成用例确认同一 charge 并发两次仅一条记录，调用次数和毫秒余额只扣一次；联合外键拒绝 tenant_id 与 Run 所属租户不匹配。 |
| 成功命令重复调用 | 计划中：Provider 一次；真实调用次数余额和时间余额只扣一次；两次请求均有审计 |
| 失败和 outcome_unknown 重试 | 同一逻辑调用不重复扣减；Provider 重试沿用原 key；非幂等 command 不自动重试 |
| 并发与进程重启 | 已实现并验证并发 goroutine 争用同一扣减标识只产生一条记录；重建 ledger 对象后余额不恢复。真实进程重启仍未验证。 |
| 修改输入或执行身份 | 重复标识冲突在 Provider 前拒绝；原余额、结果和绑定不被覆盖 |
| 扣减事务崩溃 | 余额与扣减记录同时提交或同时回滚 |
| 租约接管 | 未过期调用拒绝并发执行；过期接管依赖 Provider 保证；旧 token 提交失败 |
| 租户隔离 | 已实现并验证：NOSUPERUSER NOBYPASSRLS 角色无法读取或更新另一租户账本记录，账本 SQL 显式带 tenant_id。 |
| 迁移 | 版本唯一；空 PG16 和已有数据的 PG16 均可升级；旧幂等记录拒绝自动重放 |
| 运行时 | 真实 Bald workflow-engine 在 PG 与 Temporal 路径完成能力调用、重启和恢复；不依赖 acceptance 开关 |

2026-12-21 已执行：Broker/platform 单元测试通过；最新 0017 迁移后，一次性 PG16 空库上的 `TestPostgresBudgetLedgerDeduplicatesConcurrentCharges` 带 race detector 通过，覆盖并发重复扣减、输入/策略冲突、预算不足、ledger 重建后的余额不变、租户与 Run 所属关系校验，以及非 BYPASSRLS 角色的跨租户读写隔离。`make lint`、`make test`、`make build`、`make vet`、结构/依赖/租户/Capability 门禁及完整 PG16 + JetStream `make test-containers` 均通过。完整生产 Broker 流程、事务故障注入、真实能力调用进程重启、租约接管/旧 fencing token、既有数据迁移，以及真实能力 Provider 装配仍未完成。完整状态见 [`spec/acceptance/capability-budget-ledger.md`](../../spec/acceptance/capability-budget-ledger.md)。
