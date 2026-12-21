# A5 变更单 P1-CR-36：Capability Catalog 的内置能力租户范围

状态：已批准并实现（用户于 2026-12-21 批准建议裁决；PG16 + JetStream integration/race 验收通过）。

## 冲突与证据

- `docs/b2-lower-contracts.md` § cp.capabilities 说明内置能力存入全局 `cp.capabilities`；同一文档 § RLS 为 `tenant_id IS NULL` 的内置能力允许所有租户读取，并要求 tenantcheck 白名单例外。
- 当前 `migrations/0002_cp_core.up.sql` 的 `cp.capabilities` 是全局表，没有 `tenant_id`；租户能力另存于 `cp.tenant_capabilities`，并启用 tenant_id RLS。
- 用户提供的根 AGENTS.md § 1.8 将 cross-tenant-by-design 例外限定为 `ClaimTasks` 和 scheduler 对 `cp.tenants` 调度元数据的读取，并要求不能读取租户业务数据。
- P1 目标要求 workflow-engine 经 Broker 查询 manifest；生产 Catalog 必须明确是否可读取全局内置 manifest。按旧 B2 直接查询将违反当前 AGENTS.md；只查 tenant_capabilities 则现有全局内置能力不可见。

## 建议裁决

允许 `internal/platform` 的 Capability Catalog 对全局 `cp.capabilities` 做只读查询，作为唯一新增的跨租户数据例外。该查询只能选择精确 name/version 的 manifest 与 kind，不读其它租户业务数据；代码上方使用 `-- tenant-isolation: cross-tenant-by-design` 注释，tenantcheck 白名单和 B2/C15/AGENTS 同步收窄到该单表/单查询。租户私有能力仍必须显式带 tenant_id 并受 RLS 保护；命名冲突时拒绝，不允许 tenant row 静默覆盖全局记录。

这样保留现有内置 manifest 发布模型，同时将例外限定为只读平台注册表。若不批准该例外，备选是另做“全局 manifest 向租户表发布/复制”的控制面流程；这将需要新增写入、版本同步和部署验收，不适合在本切片中隐含决定。

## 影响

批准建议后，可实现 `broker.Catalog` 的只读 PostgreSQL adapter，并以 PG16 验收全局 manifest 读取、租户私有 manifest 隔离、同名冲突拒绝和非 BYPASSRLS 行为。拒绝建议则暂停 Catalog adapter，另立租户发布/复制设计。

## 决策与实现状态

用户批准建议裁决。已实现 `broker.Catalog` PostgreSQL adapter：从 ExecContext 读取规范 tenant_id，在事务内设置 RLS 租户上下文；租户私有查询显式限定 tenant_id，全局目录查询只取精确 name/version 的 kind/manifest。全局与租户记录同时命中时拒绝；manifest 的 kind/name/version 与数据库键不一致时拒绝。

`AGENTS.md`、C15 F8、B2 RLS 契约和 tenantcheck 已同步。PG16 + JetStream integration/race 验收覆盖两个租户读取全局能力、私有能力仅对所属租户可见、同引用冲突拒绝及缺少 ExecContext 拒绝。Catalog 已实现并验证；Limiter、Provider、InvocationLedger、Auditor 与 workflow-engine Broker 生产装配仍未完成。
