# Capability Broker 预算账本验收契约

状态：已决定但未完成。本文记录 P1-CR-34 的可执行验收边界。

## 已实现并验证

- 2026-12-21 通过：一次性 PG16 空库迁移到 0017 后，TestPostgresBudgetLedgerDeduplicatesConcurrentCharges 在 -race 下通过。测试覆盖并发重复扣减、输入/策略冲突、预算不足、重建 ledger 实例后的余额不变、联合外键拒绝租户与 Run 不匹配，以及 NOSUPERUSER NOBYPASSRLS 数据库角色的跨租户读取和更新隔离。
- Broker 预算端口接收能力引用、稳定扣减键、原始输入 SHA-256 和预留时长；租户、Run、主体、策略版本与截止时间从 ExecContext 读取。调用方 key 为空时，内部扣减键由 RunID/NodeID/能力引用生成，Provider key 不变。
- 账本端口从 Run 的不可变 `execution_context.budget` 快照初始化逐 Run 余额。相同 `(tenant, run, capability, idempotency key)` 只在能力、输入指纹、主体、策略版本、预留时长和租约截止时间都匹配时复用；不匹配返回冲突。
- 首次扣减在一个 PostgreSQL 事务中完成：设置租户上下文、创建初始余额、锁定余额、检查预算、更新调用次数/毫秒并插入扣减记录。事务失败时 PostgreSQL 原子回滚。所有账本读写显式含 `tenant_id`，两表均启用 RLS。
- 2026-12-21 通过：`GOCACHE=/private/tmp/lantai-go-cache go test ./internal/capability/broker ./internal/platform`。该命令验证编译与单元测试；没有启用 integration build tag。

## 未验证 / 尚未完成

- 2026-12-21 通过：修复 channel-gateway shutdown 数据竞争和 scheduler 测试对共享全局租户数据的假设后，`GOCACHE=/private/tmp/lantai-go-cache make test-containers` 全套 PG16 + JetStream 集成验收通过。
- 尚未覆盖扣减事务中途故障注入、Capability Provider 真实能力调用下的进程重启、租约接管与旧 fencing token 拒绝。测试重建 ledger 对象只验证数据库记录可恢复，不等同进程级崩溃验收。现有 fencing token 记录用于后续调用记录协同；预算账本本身不实现 Provider lease 接管。
- Broker 生产装配、Authorizer、Limiter、Provider、Audit 和完整 Invocation Ledger 仍未齐备；runtime fail-closed。虽然 mixed runtime 的 Bald 进程重启验收通过，但该验收使用不可用 Broker fixture，不证明真实 Capability 调用装配或其重启恢复。此端口不能单独被视作可供生产使用的 Broker。
- 现有扣减只消耗 `remaining_calls` 和 `remaining_ms`；token 与 cost 字段从 Run 快照持久化，但本接口没有实际 token/cost 用量，不能声称它已经扣减这两类预算。
- 需完成既有数据 PG16 升级验收、真实 Capability Broker 能力调用装配与重启恢复验收，之后才能评估 P0-CR-13 的预算验收项。

## 后续门禁

2026-12-21 已通过：`GOCACHE=/private/tmp/lantai-go-cache make lint test build vet structure-check dep-check tenant-isolation-check capability-lint` 和 `git diff --check`。`make test` 使用全仓 race detector；PG16 + JetStream 集成套件也在 race detector 下通过。构建和 lint 有 Go 缓存目录权限告警，但命令均以退出码 0 完成。
