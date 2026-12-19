# A5 变更单 P0-CR-10：workflow worker 的租户发现

状态：已接受（2026-12-15；用户要求以 A1 总体设计为基线并授权细节决策）。
级别：L2（增加平台级 scheduler 对租户调度元数据和行内轮转状态的受控读取，不改变单租户业务查询）。

## 冲突与原因

A1 §7、P0-CR-07 与已接受的调度方案要求 worker 枚举 active `cp.tenants`，使用持久状态完成多副本公平轮转，再为每个租户构造 `ExecContext`。仓库 AGENTS.md 第 8 条要求业务查询带 `tenant_id` 条件，原有跨租户例外只有 `ClaimTasks`。租户目录枚举本身无法按单一租户过滤，因此需要明确限定平台 scheduler 的元数据读取例外。

## 建议决议

为专用平台 scheduler 增加唯一、明确的跨租户元数据读取例外：调度器可读取 cp.tenants 的 tenant_id、status、scheduler_weight、scheduler_current_weight，只选择 status=active 的租户。smooth weighted round-robin 当前权重存储在各自 cp.tenants 行中；持久选择事务按 tenant_id 排序锁定 active 行、计算并更新权重。代码只落在 internal/platform scheduler repository；所有 Run、task、timer、signal、event、outbox 查询仍必须按单个 tenant_id 并使用 RLS。每条例外查询上方写 cross-tenant-by-design 注释，静态检查只允许指定候选扫描和 schema 检查。

同步 AGENTS.md 第 8 条、C15 tenant isolation 说明、tenantcheck 扫描范围与测试，并记录例外只用于候选发现及公平轮转。不能将通用跨租户访问权限授予 workflow engine 其他查询。

## 影响面

- 代码：新增平台 scheduler tenant source 与 worker 循环装配；逐租户构造 ExecContext 后调用已有 timer/signal/outbox 事务处理器。
- 数据：cp.tenants 增加 scheduler_weight（默认 1、约束 1–1000）和 scheduler_current_weight（默认 0）；不新增缺少 tenant_id 的表。
- 测试：租户 active/suspended 过滤、查询注释/白名单、多个 scheduler 竞争、租户间公平性及逐租户 RLS 集成覆盖。
- 回退：停用 scheduler component 并撤回白名单/例外；租户内事务原语保持可用。

## 裁决

A1 §13.3 要求所有表带 tenant_id，因此调度状态与 cp.tenants 租户行同存，不新增全局无 tenant_id 表。A1 §16.3 要求按租户加权轮转；数据库事务通过按 tenant_id 排序锁定 active 租户行实现跨副本原子选择，锁只覆盖选择与权重更新，不包住租户工作。停用租户不参与候选；重新激活时保留其行内权重状态。

## 实现补充（2026-12-16）

每轮在同一事务内按 tenant_id 锁定 active 候选，计算 smooth weighted round-robin，再通过 pgx Batch 批量发送逐租户权重 UPDATE。权重更新仍以 tenant_id 条件命中各自行；只缩短数据库往返，不扩大元数据读取例外，也不修改选择语义。

新增第二个权重写入失败后整轮回滚的注入测试、与参考算法逐轮选择及最终持久权重对照，并保留多副本并发公平性验收。单条 CTE 实验未改善完整负载，已撤回，失败结果保留于 docs/measurements/p0/workflow-100k-atomic-scheduler.json。tenantcheck 新增 WITH 查询检查，防止 CTE 因首关键字不同而绕过闸门。
