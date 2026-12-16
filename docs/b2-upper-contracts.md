# B2 契约包（上）：C2 ADR 集 · C4 数据库设计 · C5 工作流 DSL 规范

版本：v1.0 草案　｜　日期：2026-12-05　｜　前置：架构设计文档 v1.0、B1 管理与需求包、C15 仓库骨架与护栏规范

## 摘要

本包把架构文档里"为什么这样做"（ADR）、"数据怎么存"（DDL）、"流程怎么写"（DSL）落成可校验的契约。三份文档是 P0.1 至 P0.5 的直接输入。核心结论：

1. 架构文档 §7.5 的 `run_events` 建表语句在 PostgreSQL 里**无法执行**：分区表的主键必须包含分区键。本包给出修正方案（ADR-15）。
2. `tasks` 的唯一约束 `(run_id, node_id, attempt)` 在 `map` 和 `loop` 场景下会冲突，需要加 `iteration_key`（C4 §2.4）。
3. 架构文档 §7.2 的 DSL 示例有节点没写 `next`，而 B2 场景 A 写了。本包规定**不允许按数组顺序隐式落到下一个节点**（C5 §6，规则 E007）。
4. 租户隔离的"每条查询带 `tenant_id`"在任务领取这一条上天然跨租户。本包把它登记为唯一白名单例外，并规定之后所有操作回到单租户（C4 §3）。

已评审的 L1 级措辞更正和需要你批准的变更，集中在第 0 节。

---

## 0. 本包的读取范围、冲突与待你确认

### 0.1 我读到了什么，没读到什么

| 文档 | 读到的范围 | 没读到 |
|---|---|---|
| 架构设计文档 v1.0 | §1 至 §7.5 的执行循环第 3 步（回复在此被截断） | §7.5 后半、§8 以后，包括 §9 Capability 契约、Agent 设计、§16.1 目录结构、§21 开放问题 |
| B1 管理与需求包 | A1 至 A5、PRD、场景 A 的流程文件前大半 | 场景 A 末尾、场景 B、C、B3 SRS、B4 术语表、D1 编码规范、D2、D6 的正文 |
| 项目管理基线总览 | 全文 | 无 |
| bald 仓库 | README、AGENTS.md、设计判据、框架契约总览（前半） | 存储设计、质量门禁、蒸馏卡全文 |

**直接后果**：

- C15 第 1 节的目录树是我按 B1 总览第 7.1 节"目录见架构文档 16.1"以及已知路径（`internal/workflow/interpreter`、`internal/sandbox/egressproxy`、`sdk/typescript`）推出的**提案**，不是对 §16.1 的复述。若 §16.1 与之不同，以你确认的为准，C15 随之修订。请把架构文档 §16.1 贴给我，或直接回复"以 C15 为准"。
- 本包第 4 节以后涉及 Capability 字段的部分，只用了架构文档 D8、§7.3、§7.5 与 B2 场景 A 里出现过的字段，没有重新发明 §9 里可能已有的字段。

### 0.2 仓库内已发现的不一致（建议按 L1 修正）

| # | 位置 | 现状 | 应改为 |
|---|---|---|---|
| 1 | 架构文档 §1 关键假设、G5、§4.1 | 首批渠道为飞书、钉钉、企微 | B1 已确认首批只做飞书，其余入需求池 |
| 2 | 架构文档 G7 | "单二进制加 SQLite/PG 启动" | 只用 PostgreSQL，开发环境容器起 PG |
| 3 | 架构文档 §7.2 示例 | `parse`、`review`、`legal_approval` 等节点无 `next` | 见本包 C5 规则 E007，示例需补全 |
| 4 | 仓库命名 | 仓库名 lantai（兰台），B1 A1.1 项目代号"太极" | **已确认**：对外统一用 lantai（兰台），module 路径保持 `github.com/kalandramo/lantai`；"太极"降为内部代号（见 B1 A1.1） |
| 5 | 项目管理基线总览 §5.2 | 范围含钉钉、企微 | 与 B1 A1.2 不一致，以 B1 为准，总览应更新 |

### 0.3 需要你批准的变更（均在 M0 冻结之前，所以不算 L3）

| 编号 | 变更 | 原因 |
|---|---|---|
| CR-01 | `run_events` 主键改为 `(run_id, seq, created_at)`，`seq` 唯一性由引擎在 `runs` 行锁下分配保证 | PG 分区表主键必须含分区键 |
| CR-02 | `tasks` 增加 `iteration_key` | `map`、`loop` 会产生同一 `node_id` 的多个并行实例 |
| CR-03 | DSL 禁止隐式顺序流转，非终止节点必须显式 `next` | 否则静态检查无法证明控制流只由声明决定 |
| CR-04 | 任务领取查询作为 F8 唯一白名单例外 | 领取是跨租户的调度动作 |

### 0.4 验证说明

本包的 SQL 和 JSON 我没有在 PostgreSQL 或校验器里运行过。落地前需要 P0 的 CI 跑一遍 `migrate up`、`sqlc generate` 和 Schema 校验，把报错贴回来我修。

---

# 第一部分　C2 架构决策记录（ADR）集

## 1. 格式与规则

- 每条 ADR 含：状态、背景、决议、代价、**护栏**（怎么在代码或 CI 里钉死它）。
- 状态取值：`已接受`（M0 前评审通过）、`待确认`（等你回复）、`已替代`。
- ADR 与 C15 的关系：C15 第 3 节禁止清单里的每一条，都应能追溯到至少一条 ADR；没有 ADR 支撑的禁止项不得新增。

## 2. D1 至 D10 展开

| ADR | 决议 | 关键代价 | 护栏（对应 C15） | 状态 |
|---|---|---|---|---|
| D1 Go 内核 | 平台内核（身份、策略、引擎、调度、网关、沙箱编排、审计）用 Go | 插件动态性弱，靠进程外协议补 | 内核目录只含 `.go`；TS 只在 `sdk/`、`web/`、插件内 | 已接受 |
| D2 进程外插件协议 | 禁用 Go `plugin` 包；插件经 Unix socket 的 gRPC 通信 | 每次调用有 RPC 开销，亚毫秒到毫秒级为经验值，**P0.7 需实测** | F14、C15 §5.4 | 已接受 |
| D3 DSL 加解释器 | 控制流只由解释器按 DSL 决定 | 表达力受限，复杂逻辑进 `code` 节点 | F1、F2、F6 | 已接受 |
| D4 Temporal 执行后端 | P0 PG 引擎实测未达 3,000 tasks/s 与 200ms 调度 P95，按 A1 §7.8 切换 Temporal；PostgreSQL 保留定义与投影 | 额外 Temporal 集群/存储及 projection 一致性运维 | F3、F8；G2 裁决见 docs/changes/P0-G2-workflow-backend.md | G2 已裁决；adapter 在 P1 落地 |
| D5 Workflow Port | API、Channel、Agent 只依赖 port 接口；Temporal 为首个生产 adapter | 多一层接口 | internal/workflow/port 是唯一对上入口 | 已接受，G2 后升级为强制 |
| D6 Agent 有界活动 | Agent 节点必须有预算、Schema、置信度出口 | 不支持开放式自主任务 | F4、PRD 原则 2；DSL 规则 E012 | 已接受 |
| D7 沙箱 | 用户代码默认 gVisor 或 microVM，默认全禁网 | 冷启动成本，靠预热池 | F9 | 已接受，G2 复核 |
| D8 Capability 目录 | Tool、Command、Query、Event 是 Capability 的子类型 | 契约治理成本 | F4、F5 | 已接受 |
| D9 渠道网关独立 | 去重、验签、限流在网关层，Agent 不碰渠道细节 | 多一个服务 | C15 §4 依赖矩阵 | 已接受 |
| D10 四类日志分层 | 交互、Agent、工作流、审计分开存、分保留期 | 需要统一 envelope（C10） | `run_events` 与 `audit_events` 是两张表 | 已接受 |

## 3. 新增 ADR（来自 B1 的确认与本包发现）

### ADR-11　以 bald 作为服务装配底座

- **背景**：B1 §0.3 Q1 建议采用，已确认。
- **决议**：各服务进程通过 `appspec.json` 与 bald 的 `MustServe`、contract Provider 装配；只用其装配、错误模型、多租户存储契约、审计契约、中间件链、健康检查。**不用** bald 的 `workflow`（argo）包。
- **依赖对象与版本**（2026-12-05 核对 `go.mod` 修正）：bald 是多模块仓库，各子模块独立打 tag。lantai 依赖的是子模块 `github.com/kalandramo/bald/pkg`，固定到 `v0.18.0`，不是框架根模块的 `v0.63.0`，也不是 cli 的 `v0.21.x`——这三条是互不相同的版本线。升级策略盯 `bald/pkg` 这条线：根模块或 cli 发新版不代表 pkg 变了，反之亦然。C15 §1 与 `go.mod` 中的注释同步为「`bald/pkg` 固定到明确 tag，不跟踪 main」。
- **import 面约束**：仓内只有两个包可以 import bald 子包——`internal/platform`（只 `pkg/appkit` 等装配相关）与 `internal/execctx`（只 `pkg/contextx`，见 ADR-12）。其余任何包 import 任何 bald 子包，CI dep-check 阻断。
- **代价**：引入对 `bald/pkg` 版本的耦合；bald 多处标注 reference-only，需 P0.0 验证（风险 R11）。
- **护栏**：C15 §8、F8、C4 §3；`execctx` 只 import `bald/pkg/contextx`（C15 §8）；新增测试 `TestRegisterTenantCalledAtBootstrap` 与 `TestControlPlaneDTOTenantFieldInjected`。依赖的 bald 子模块为 `bald/pkg v0.18.0`。
- **状态**：已接受（Q1 已确认，版本对象经 `go.mod` 核对订正）。

### ADR-12　数据访问分两条路径，共用同一租户闸门（v2，经 bald v0.63.0 源码核对）

- **背景**：B1 §0.3 Q2 建议采用，已批准。为验证可行性，直接核对了 bald v0.63.0 的 `pkg/store`、`pkg/contextx` 源码（而非只读文档），确认其租户隔离机制可以直接复用，不需要我们另写一套。
- **决议**：
  1. 控制面 `cp.*` 表经 bald `pkg/store.Store[T]` + `contrib/store-gorm` 访问。租户隔离由 bald 的 `shouldIsolate(ctx)` 闸门自动完成：已注册租户维度但 `ctx` 取不到值时返回 `ErrMissingTenant`（fail-closed，不是静默放行），与本文档 F8 的语义一致，不重复实现。
  2. `cp.capabilities`（内置能力，无 `tenant_id` 列）用 `store.WithPlatformLevel[Capability]()` 声明为平台级实体，跳过租户过滤；`cp.tenant_capabilities`（租户自有能力）走正常 `Store[TenantCapability]`，不加任何 option。两张表已在 C4 §2、迁移 `0002_cp_core` 落地（见「cp.capabilities 拆分」决策记录）。
  3. 工作流热路径（`wf.*`：任务领取、租约、事件追加）继续绕开 bald `pkg/store`，直接用 `pgx`+`sqlc`。例外原因明确限定为三点，不是"更快"这种笼统理由：分区表 DDL 形状（`run_events` 主键含分区键）、`FOR UPDATE SKIP LOCKED` 领取语义、按事务 `SET LOCAL lantai.tenant_id` 驱动 RLS——这三者都不在 `Queryable[T]`/`DBProvider[T]` 的契约范围内。
- **两个必须遵守的操作细节（源码核对时发现，不这样做会导致隔离静默失效）**：
  1. **`store.RegisterTenant("tenant_id", store.DefaultTenantFunc)` 必须在服务启动阶段调用一次**，放在 `internal/platform` 的装配序列里，不是每次请求调用一次。bald 故意不在 `init()` 里隐式注册（避免对非多租户业务静默注入隔离条件），这意味着**漏掉这一行调用，`shouldIsolate` 会判定为"非多租户应用"，`cp.workspaces` 等表对所有租户可见，且不报任何错误**。`internal/platform` 的启动自检测试必须包含"调用过 `RegisterTenant`"这一项，不能只测"编译通过"。
  2. **`internal/controlplane` 下所有对应 `cp.*` 表的 Go 结构体，字段必须能被 bald 的反射注入命中**：字段名 `TenantID`（转 snake_case 后等于 `tenant_id`），或显式打 `gorm:"column:tenant_id"` / `json:"tenant_id"` 标签三选一。bald 的 `injectWriteTenant` 找不到匹配字段时**跳过写入，不报错**——这是比报错更危险的失败模式：代码能编译、能跑、测试可能也通过（如果测试本身没检查租户字段被正确覆写），但 `Create`/`Update` 实际没有被强制写入正确租户，相当于把"防止跨租户写入"这道防线悄悄拆掉。B3 交付控制面代码时，每个 DTO 必须有一条测试断言："用租户 A 的 context 调用 Create，落库后读出来的 `tenant_id` 字段确实是 A，不是调用方传入的其他值"。
- **代价**：两套数据访问风格并存；`RegisterTenant` 的调用时机依赖人工记住写进启动序列，不是类型系统能强制的，因此第 7.2 节必须加一条行为测试覆盖它。
- **护栏**：F8、C4 §3；新增测试 `TestRegisterTenantCalledAtBootstrap`（断言 `internal/platform` 启动后 `store` 包的全局注册表非空）与 `TestControlPlaneDTOTenantFieldInjected`（每个 `cp.*` 对应 DTO 各一条）。
- **状态**：已接受（源码验证通过，无需 bald 侧变更）。

### ADR-13　平台自身存储只用 PostgreSQL 16+

- **决议**：不支持 SQLite、MySQL 作为平台存储。MySQL 只作为被集成系统的连接器目标。
- **代价**：开发机必须有容器运行时；引擎、事件日志、元数据争用同一实例（风险 R13）。
- **护栏**：引擎表放独立 schema `wf`，事件日志分区；P95 调度延迟超过 200ms 触发拆库（A3 R13）。
- **状态**：已接受。

### ADR-14　首批渠道只做飞书，抽象保持渠道无关，但不预留未来字段

- **决议**：标准事件模型按渠道无关设计，用"伪渠道适配器"契约测试覆盖第二个渠道的形状。不在 proto、DSL、DDL 中为钉钉、企微预留字段（A5.4，bald J8）。
- **代价**：加渠道时可能需要 L2 变更。
- **状态**：已接受。

### ADR-15　`run_events` 分区与主键

- **背景**：架构文档 §7.5 写的是 `PRIMARY KEY (run_id, seq)` 加 `PARTITION BY RANGE (created_at)`。PostgreSQL 要求分区表上的唯一约束必须包含全部分区键列，该语句会报错。
- **备选**：
  1. 主键 `(run_id, seq, created_at)`，`seq` 由引擎保证唯一。保留按时间删分区做保留期。
  2. 按 `HASH(run_id)` 分区，主键 `(run_id, seq)` 可保持，但无法按时间整分区删除，保留期要靠 DELETE。
- **决议**：选 1。引擎在更新 `runs` 行（乐观锁 `version`）的同一事务内递增 `runs.last_event_seq` 并用其作为新事件的 `seq`，因此同一 Run 内 `seq` 不会重复。
- **代价**：数据库不替我们兜底 `(run_id, seq)` 唯一；需要测试覆盖。
- **护栏**：属性测试"并发推进同一 Run 时 seq 连续无重复"；DDL 不增加不被引擎使用的唯一约束。
- **状态**：已接受（CR-01，见 `docs/decisions-log.md`）。

### ADR-16　默认拒绝的枚举化

- **决议**：以下默认值不是配置项，而是 Schema 枚举里**没有放行选项**：沙箱网络（`DenyAll`）、审批超时（无 `approve`）、Agent 能力白名单（空集）。
- **护栏**：F9、F10、规则 E012。
- **状态**：已接受。

---

# 第二部分　C4 数据库设计

## 1. 通用约定

| 项 | 约定 |
|---|---|
| 版本 | PostgreSQL 16+ |
| Schema | `wf`（引擎运行态）、`cp`（控制面）、`aud`（审计）。跨 schema 不建外键，用应用层保证 |
| 主键 | `uuid`，由应用生成（UUIDv7，便于索引局部性） |
| 租户 | **每张表必有 `tenant_id uuid NOT NULL`**（D2 规范 7.1） |
| 时间 | 一律 `timestamptz`；解释器所需的"当前时间"来自事件的 `occurred_at` 字段，不读数据库时钟 |
| 迁移 | `migrations/NNNN_name.up.sql`，每个迁移向前兼容两个版本；删列分两次发布 |
| 大对象 | 超过 64 KB 的节点输出存对象存储，`context` 里只放 URI |
| 命名 | 表名复数下划线；索引 `idx_<表>_<列>`；约束 `ck_`、`uq_` 前缀 |

## 2. 引擎运行态表（schema `wf`）

### 2.1 `runs`

```sql
CREATE TABLE wf.runs (
  tenant_id       uuid        NOT NULL,
  run_id          uuid        PRIMARY KEY,
  workspace_id    uuid        NOT NULL,
  flow_id         uuid        NOT NULL,
  flow_version    bigint      NOT NULL,           -- 创建时固化，之后不变
  agent_versions  jsonb       NOT NULL DEFAULT '{}'::jsonb, -- {"contract-reviewer": 5}，创建时固化
  policy_ver      text        NOT NULL,           -- 创建时固化
  execution_context jsonb,                         -- Run 启动身份快照；历史 Run 可为 NULL，禁止用 worker 身份补齐
  state           text        NOT NULL,
  context         jsonb       NOT NULL DEFAULT '{}'::jsonb,   -- 节点输出索引，大对象为 URI
  trigger_id      text        NOT NULL,
  principal       jsonb       NOT NULL,           -- 发起者快照
  session_id      uuid,
  parent_run_id   uuid,
  parent_node_id  text,                           -- subflow 调用点
  depth           int         NOT NULL DEFAULT 0, -- 子流程深度
  last_event_seq  bigint      NOT NULL DEFAULT 0, -- ADR-15
  version         bigint      NOT NULL DEFAULT 0, -- 乐观锁
  created_at      timestamptz NOT NULL,
  updated_at      timestamptz NOT NULL,
  CONSTRAINT ck_runs_state CHECK (state IN
    ('Pending','Running','Waiting','Succeeded','Failed','TimedOut',
     'Cancelling','Cancelled','Compensating','Compensated','CompensationFailed')),
  CONSTRAINT ck_runs_depth CHECK (depth >= 0 AND depth <= 8)
);
-- execution_context 固化 A1 §5.3 的 Run 级身份：租户、workspace、principal、RunID、TraceID、初始 BudgetLease、PolicyVer、DataClass、Deadline。
-- NodeID/Attempt 随当前 task 派生；预算实时余额由 Capability Broker 权威账本维护，不回写此不可变快照。
CREATE INDEX idx_runs_tenant_state ON wf.runs (tenant_id, state, updated_at);
CREATE INDEX idx_runs_session      ON wf.runs (tenant_id, session_id) WHERE session_id IS NOT NULL;
CREATE INDEX idx_runs_parent       ON wf.runs (tenant_id, parent_run_id) WHERE parent_run_id IS NOT NULL;
```

说明：`depth` 上限 8 是**起始值（估算）**，DSL 里 `subflow.max_depth` 不得超过它。`CompensationFailed` 触发告警（见 E3，待交付）。

### 2.2 `run_events`（修正版，ADR-15）

```sql
CREATE TABLE wf.run_events (
  tenant_id   uuid        NOT NULL,
  run_id      uuid        NOT NULL,
  seq         bigint      NOT NULL,
  created_at  timestamptz NOT NULL,
  type        text        NOT NULL,
  schema_version smallint NOT NULL DEFAULT 0, -- 0 = 历史格式；新事件按 payload schema 版本写入
  payload     jsonb       NOT NULL,
  prev_hash   bytea       NOT NULL,   -- 同一 run 上一事件的 hash，首事件为 32 字节零值
  hash        bytea       NOT NULL,   -- sha256(prev_hash || canonical_json(type,payload,seq,created_at))
  PRIMARY KEY (run_id, seq, created_at)
) PARTITION BY RANGE (created_at);

CREATE INDEX idx_run_events_tenant ON wf.run_events (tenant_id, run_id, seq);
-- 按月分区；迁移脚本只创建分区模板，分区由 pg_partman 或运维作业创建（E4 保留期）
```

约束：`run_events` **只允许 INSERT**。`lantai_engine` 角色对其只授予 `INSERT, SELECT`，不授予 `UPDATE, DELETE`；删除只通过 `DROP PARTITION`，由独立的保留期角色执行。

### 2.3 `node_executions`

```sql
CREATE TABLE wf.node_executions (
  tenant_id      uuid        NOT NULL,
  run_id         uuid        NOT NULL,
  node_id        text        NOT NULL,
  iteration_key  text        NOT NULL DEFAULT '',   -- CR-02
  attempt        int         NOT NULL,
  state          text        NOT NULL,
  started_at     timestamptz,
  finished_at    timestamptz,
  error_class    text,                              -- retryable | fatal | policy_denied
  error_message  text,
  PRIMARY KEY (run_id, node_id, iteration_key, attempt),
  CONSTRAINT ck_node_state CHECK (state IN
    ('Scheduled','Running','Succeeded','Retrying','Failed','Skipped','Compensated'))
);
CREATE INDEX idx_node_exec_tenant ON wf.node_executions (tenant_id, run_id);
```

### 2.4 `tasks`

```sql
CREATE TABLE wf.tasks (
  task_id        uuid        PRIMARY KEY,
  tenant_id      uuid        NOT NULL,
  run_id         uuid        NOT NULL,
  node_id        text        NOT NULL,
  iteration_key  text        NOT NULL DEFAULT '',   -- CR-02：map 的下标、loop 的轮次
  attempt        int         NOT NULL,
  queue          text        NOT NULL,
  payload        jsonb       NOT NULL,
  run_at         timestamptz NOT NULL,
  lease_owner    text,
  lease_until    timestamptz,
  created_at     timestamptz NOT NULL,
  CONSTRAINT uq_tasks_identity UNIQUE (run_id, node_id, iteration_key, attempt)
);
CREATE INDEX idx_tasks_claim ON wf.tasks (queue, run_at)
  WHERE lease_owner IS NULL OR lease_until IS NOT NULL;
```

领取查询（**C15 F8 的唯一白名单例外**，CR-04）：

```sql
-- name: ClaimTasks :many
-- tenant-isolation: cross-tenant-by-design（调度器领取，不读业务数据；领到后所有操作必须携带 tenant_id）
UPDATE wf.tasks t
   SET lease_owner = @worker, lease_until = now() + @lease::interval
 WHERE t.task_id IN (
   SELECT task_id FROM wf.tasks
    WHERE queue = @queue
      AND run_at <= now()
      AND (lease_owner IS NULL OR lease_until < now())
    ORDER BY run_at
    LIMIT @batch
    FOR UPDATE SKIP LOCKED)
RETURNING t.task_id, t.tenant_id, t.run_id, t.node_id, t.iteration_key, t.attempt, t.payload;
```

`tenant-isolation-check` 脚本只认注释行 `-- tenant-isolation: cross-tenant-by-design`，白名单文件里每一条例外都要写理由，并且需要架构师批准。

### 2.5 其余运行态表

```sql
CREATE TABLE wf.timers (
  timer_id    uuid        PRIMARY KEY,
  tenant_id   uuid        NOT NULL,
  run_id      uuid        NOT NULL,
  node_id     text        NOT NULL,
  iteration_key text      NOT NULL DEFAULT '',
  kind        text        NOT NULL,              -- wait | node_timeout | sla_due | sla_escalate | run_timeout
  fire_at     timestamptz NOT NULL,
  fired_at    timestamptz,
  CONSTRAINT ck_timer_kind CHECK (kind IN ('wait','node_timeout','sla_due','sla_escalate','run_timeout'))
);
CREATE INDEX idx_timers_due ON wf.timers (fire_at) WHERE fired_at IS NULL;

CREATE TABLE wf.signals (
  signal_id     uuid        PRIMARY KEY,
  tenant_id     uuid        NOT NULL,
  run_id        uuid        NOT NULL,
  name          text        NOT NULL,
  dedup_key     text        NOT NULL,            -- 渠道事件 ID 或回调 ID
  payload       jsonb       NOT NULL,
  received_at   timestamptz NOT NULL,
  consumed_at   timestamptz,
  CONSTRAINT uq_signals_dedup UNIQUE (tenant_id, run_id, name, dedup_key)
);

CREATE TABLE wf.outbox (
  outbox_id     uuid        PRIMARY KEY,
  tenant_id     uuid        NOT NULL,
  topic         text        NOT NULL,
  payload       jsonb       NOT NULL,
  created_at    timestamptz NOT NULL,
  published_at  timestamptz
);
CREATE INDEX idx_outbox_pending ON wf.outbox (created_at) WHERE published_at IS NULL;

CREATE TABLE wf.human_tasks (
  human_task_id uuid        PRIMARY KEY,
  tenant_id     uuid        NOT NULL,
  run_id        uuid        NOT NULL,
  node_id       text        NOT NULL,
  assignee      jsonb       NOT NULL,            -- {role|user|expr 求值后的快照}
  form_ref      text        NOT NULL,
  status        text        NOT NULL,            -- open | escalated | completed | rejected | timed_out
  due_at        timestamptz NOT NULL,
  escalated_to  jsonb,
  result        jsonb,
  decided_by    uuid,                            -- 平台 Principal，不是渠道自报用户名
  created_at    timestamptz NOT NULL,
  completed_at  timestamptz,
  CONSTRAINT ck_ht_status CHECK (status IN ('open','escalated','completed','rejected','timed_out'))
);

CREATE TABLE wf.capability_invocations (          -- Broker 幂等去重表
  tenant_id       uuid        NOT NULL,
  capability      text        NOT NULL,           -- name@version
  idempotency_key text        NOT NULL,
  status          text        NOT NULL,           -- in_flight | succeeded | failed
  result          jsonb,
  created_at      timestamptz NOT NULL,
  completed_at    timestamptz,
  PRIMARY KEY (tenant_id, capability, idempotency_key)
);
```

## 3. 租户隔离的两层保护

1. **应用层**：业务 sqlc 查询带 `tenant_id = @tenant_id`。`make tenant-isolation-check` 扫描 workflow store、controlplane 与 platform scheduler SQL；任务领取与 P0-CR-10 限定的 cp.tenants scheduler 元数据查询可逐查询注释白名单，scheduler 不得读取租户业务数据。
2. **数据库层（RLS，兜底）**：

```sql
ALTER TABLE wf.runs ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wf.runs
  USING (tenant_id = current_setting('lantai.tenant_id', true)::uuid);
-- 对 wf 下所有带 tenant_id 的表重复；tasks 的 ClaimTasks 由具备 BYPASSRLS 的 lantai_claimer 角色执行
```

- 连接获取后，由数据访问层**在事务开头** `SET LOCAL lantai.tenant_id = ...`，值来自 `execctx.FromContext`。
- `current_setting(..., true)` 在未设置时返回 NULL，策略比较为 NULL，**结果是不放行**，符合 bald J4 的 fail-closed。
- `lantai_claimer` 只能执行 `ClaimTasks` 与租约续约，不授予读取 `runs`、`run_events` 的权限。

## 4. 控制面与审计表（schema `cp`、`aud`）

本包只定表清单与关键约束，字段级 DDL 在 B2 下半部分（与 C9 API 一起）交付：

| 表 | 关键约束 |
|---|---|
| `cp.tenants`、`cp.workspaces`、`cp.members` | `workspaces(tenant_id, name)` 唯一 |
| `cp.flows`、`cp.flow_versions` | `flow_versions` 只允许 INSERT（F15）；`(flow_id, version)` 唯一；`definition jsonb` 存 DSL 的 JSON 形式，`content_hash bytea` 存规范化后的 sha256 |
| `cp.agent_defs`、`cp.agent_versions` | 同上，版本不可变 |
| `cp.apps`、`cp.triggers` | 触发器引用 `flow_versions`，灰度比例在此 |
| `cp.capabilities`、`cp.connectors`、`cp.plugin_installs` | Capability 唯一键 `(name, version)` |
| `cp.secrets` | 只存 Vault/KMS 引用，不存明文；无 `value` 列 |
| `cp.policies`、`cp.budgets` | 策略带 `version`，Run 绑定 |
| `aud.audit_events` | 追加写，哈希链；与 `run_events` 分表（D10） |

## 5. 迁移与演进规则

1. 迁移文件只加不改；已发布的迁移禁止编辑。
2. 加列必须可空或带默认值；删列分两次发布（先停止读写，下一个版本再删）。
3. 分区模板的创建与老分区清理属于运维作业，不放在应用迁移里。
4. 每次迁移 PR 必须附 `sqlc generate` 后零差异。
5. 契约兼容检查（A5.3 第 4 条）：对比迁移后的 `information_schema`，出现破坏性变化要求 L3。

---

# 第三部分　C5 工作流 DSL 规范

## 1. 范围与基本约定

- 文件格式：YAML（存储为 JSON，二者等价）；设计器与引擎只认 JSON。
- 版本标识：`apiVersion: flow/v1`。
- 表达式语言：CEL。**不预留**其他表达式语言的字段（A5.4）。
- 一个 Flow 文件由 `metadata`、`triggers`、`inputs`、`nodes` 四部分组成。
- 一切引用（capability、agent、schema、form、template）都必须带版本或相对路径，且在发布时解析为不可变引用。

## 2. 表达式规则

### 2.1 两种写法

| 写法 | 用在哪 | 语义 |
|---|---|---|
| `"${expr}"`（整串） | `input`、`inputs`、`channel`、`idempotency_key` 等取值字段 | 求值为 `expr` 的原类型（对象、数组、数字保持原样） |
| 字符串中嵌入 `${expr}` | 同上 | 求值后转字符串拼接，如 `"${run.id}:${node.id}"` |
| 裸 CEL（不加 `${}`） | `when`、`cases[].when`、`on_result[].when` | 必须求值为布尔 |

### 2.2 可用变量

| 变量 | 含义 | 可用位置 |
|---|---|---|
| `trigger` | 触发事件（渠道消息、Webhook 体、定时信息） | 全部 |
| `inputs` | 流程输入映射结果 | 全部 |
| `nodes.<id>.output` | 已完成节点的输出 | 其后可达的节点 |
| `run.id`、`run.started_at` | 当前 Run | 全部 |
| `node.id`、`node.attempt` | 当前节点 | 节点内 |
| `result` | 人工任务提交结果 | `human_task.on_result` |
| `item`、`index` | 当前元素与下标 | `map` 内部 |
| `iteration` | 当前轮次（从 0 起） | `loop` 内部 |

### 2.3 确定性约束（支撑 F1）

- **禁用**：`now()`、`random()`、任何读取环境或网络的函数。
- 需要时间时只能用 `run.started_at`、事件携带的时间戳字段，或 `wait` 节点。
- 表达式长度上限 1024 字符；求值成本上限由 `pkg/cel` 配置（起始值待 P0.2 实测校准）；超限视为发布时静态错误或运行时 `fatal` 错误。
- `nodes.<id>.output` 引用必须在静态检查中证明该节点在当前节点之前**一定**或**可能**已执行；"可能执行"的引用必须用 `has()` 保护（规则 E009）。

## 3. 顶层结构

```yaml
apiVersion: flow/v1
kind: Flow
metadata:
  name: contract-review          # ^[a-z][a-z0-9-]{1,62}$
  version: 1                     # 发布时由系统分配，作者写入值被忽略
triggers: [ ... ]
inputs: { ... }
nodes: [ ... ]
```

触发器字段：

| 字段 | 必填 | 说明 |
|---|---|---|
| `id` | 是 | 流程内唯一 |
| `type` | 是 | `channel.message`、`webhook`、`schedule`、`event`、`manual`、`subflow` |
| `channel` | `channel.message` 必填 | P1 只允许 `feishu` |
| `when` | 否 | 裸 CEL，过滤触发 |
| `cron` | `schedule` 必填 | 标准 5 段 cron，按租户时区 |

## 4. 节点通用字段

| 字段 | 说明 |
|---|---|
| `id` | `^[a-z][a-z0-9_]{0,63}$`，流程内唯一 |
| `type` | 见第 5 节 |
| `next` | 字符串，下一节点 id。`end`、`fail`、`switch` 不允许；其他类型必填（CR-03） |
| `on_failure` | `{ goto: <node_id> }`；缺省则 Run 进入 `Failed` 并触发补偿 |
| `retry` | `{ max, backoff: fixed|exponential, initial }`；`max` ≤ 10 |
| `timeout` | 时长字符串，如 `60s`；`capability`、`code`、`agent` 必填 |

时长格式：`^[0-9]+(ms|s|m|h|d)$`。

## 5. 节点类型字段规范

### 5.1 `capability`

| 字段 | 必填 | 说明 |
|---|---|---|
| `capability` | 是 | `name@version`，如 `doc.parse@1` |
| `input` | 是 | 映射，值可用 `${}` |
| `side_effect` | 条件 | 能力目录标注为 command 时必填，值 `command` |
| `idempotency_key` | command 必填 | 取值字段；若目录中该能力声明 `idempotency: none`，则不得填写，引擎强制 `max_attempts=1` |
| `compensate` | 否 | `{ capability: name@version, input?: {...} }`；缺省表示不可逆，发布时提示（规则 W002） |

### 5.2 `agent`

| 字段 | 必填 | 说明 |
|---|---|---|
| `agent` | 是 | `name@version` |
| `input` | 是 | 映射 |
| `budget` | 是 | `max_steps`、`max_tokens`、`max_cost_cny`、`timeout` **四项全必填** |
| `output_schema` | 是 | JSON Schema 路径，必须含数值字段 `confidence`（0 到 1） |
| `on_failure` | 是 | Agent 节点必须声明失败出口（规则 E012） |

Agent 节点没有 `next` 之外的"让模型决定去向"字段。`route` 只能写在其后的 `switch` 里（F2）。

### 5.3 `switch`

```yaml
- id: route
  type: switch
  cases:
    - when: "nodes.review.output.risk_level in ['high','critical']"
      goto: legal_approval
  default: write_back          # 必填
```

规则：`default` 必填；`cases` 按顺序求值，首个为真者胜。

### 5.4 `human_task`

| 字段 | 必填 | 说明 |
|---|---|---|
| `assignee` | 是 | `{ user: ... }`、`{ role: ... }` 或 `{ expr: "..." }` 三选一 |
| `form` | 是 | 表单 Schema 路径 |
| `sla` | 是 | `{ due: <时长>, escalate_to?: <assignee> }`；`escalate_to` 省略或空对象表示不升级（P0-CR-08） |
| `on_timeout` | 是 | `{ action: escalate | reject | manual }`。**枚举不含 `approve`**（F10） |
| `on_result` | 条件 | 列表，元素 `{ when, goto }`；若省略则必须有 `next` |

**运行时 SLA 执行语义（CR-16）**

以下语义在 internal/workflow/interpreter 中固化，DSL 作者无法覆盖：

**SLA 计时线**

- 若 `sla.escalate_to` 有值：在 `due` 时刻触发升级（`EscalateHumanTask` 命令），随后再等待一个相同长度的 due 窗口；窗口到期后执行 `on_timeout.action`。
- 若 `sla.escalate_to` 为空：在 `due` 时刻直接执行 `on_timeout.action`。
- `on_timeout.action: escalate` 要求存在 `sla.escalate_to`；到处置时升级到该目标并再等待一个 `due` 窗口。该额外窗口到期后保留人工任务与 waiting 状态并停止 SLA 计时，等待人工完成或 Run 取消。
- 升级窗口与初始窗口等长（均为 `sla.due` 声明的时长），这是唯一支持的语义；不支持独立的 `escalate_at` 字段（A5 L2 才能扩展）。

**`on_timeout.action` 的输出**

| action | 节点最终状态	| 写入 Scope.Nodes[nodeID] 的输出 |
|---|---|---|
| reject | succeeded（走 on_result / next） | {"approved":false,"by":"timeout"} |
| manual | 保持 waiting，不自动处置 |	— |
| 缺省 / 未声明	| failed（走 on_failure / 运行失败） |	— |

注：DSL Schema 的 on_timeout.action 枚举为 ["escalate","reject","manual"]，不含 approve（F10 阻断项，ADR-16）。

`task.completed` **事件的输出合并规则**

审批人提交后，解释器把 TaskResult 与以下两个字段合并后写入 Scope.Nodes[nodeID]：

- "approved": true/false（task_status == "completed" 时为 true，"rejected" 时为 false）
- "decided_by": "<principal_id>"（来自事件的 DecidedBy 字段）

原 TaskResult 中与上述键同名的字段会被覆盖，其余字段保留。on_result 的 CEL 表达式在此合并结果之上求值，可直接引用 nodes.<id>.approved。

### 5.5 `wait`（B2 声明"以 C5 为准"的最终语法）

三种形态，三选一：

```yaml
- id: cool_off                        # 1. 固定时长
  type: wait
  for: 3d
  next: escalate

- id: await_reply                     # 2. 等信号，带超时分支
  type: wait
  signal: sales_reply
  timeout: 3d
  on_timeout: { goto: escalate_to_manager }
  next: process_reply

- id: until_deadline                  # 3. 等到某时刻（CEL 求值为时间戳）
  type: wait
  until: "inputs.deadline"
  next: proceed
```

规则：等待上限 `timeout`、`for` 不得超过 30d（起始值，估算，可由租户策略调低）；`signal` 名在流程内必须有对应的发送方声明或外部 API 文档（规则 W004）。

### 5.6 `loop`、`map`、`parallel`、`subflow`

| 类型 | 关键字段 | 硬规则 |
|---|---|---|
| `loop` | `max_iterations`（必填，1 至 100）、`while`（裸 CEL）、`body`（节点 id 列表入口） | 无 `max_iterations` 发布失败（F6，规则 E005） |
| `map` | `over`（取值字段，求值为数组）、`body`、`max_concurrency`（必填，1 至 50）、`max_items`（必填，≤ 1000） | 项目数超过 `max_items` 运行时 `fatal` |
| `parallel` | `branches`（至少 2 个入口 id）、`join: all|any` | 各分支不得共写同一输出键 |
| `subflow` | `flow`（`name@version`）、`input`、`max_depth`（必填，≤ 8） | 静态检查调用图无环，或环上必有 `max_depth` |

上述数值上限为起始值（估算），在 P0.2 与 P0.5 后可经 L2 调整。

### 5.7 其他类型

| 类型 | 字段 |
|---|---|
| `code` | `runtime: ts`（P1 唯一取值）、`entry`、`input`、`side_effect`（`none`|`command`）、`network: []`（出站域名白名单，默认空即 DenyAll，F9） |
| `transform` | `expr`（CEL）、`output_key` |
| `channel.send`、`channel.reply` | `channel`、`template`、`input`；属副作用节点，默认视为 `command`，同样要求幂等键 |
| `end` | 无其他字段 |
| `fail` | `reason`（取值字段） |

## 6. 静态检查规则（发布前必过，`internal/workflow/dsl`）

错误（E）阻断发布，警告（W）要求发布者确认。

| 编码 | 级别 | 规则 |
|---|---|---|
| E001 | E | 节点 id 重复，或符合不了命名规则 |
| E002 | E | `next`、`goto` 指向不存在的节点 |
| E003 | E | 存在从任何触发器都不可达的节点 |
| E004 | E | 存在不可达 `end`/`fail` 的路径（死循环或悬空） |
| E005 | E | `loop` 缺 `max_iterations`；`map` 缺 `max_items` 或 `max_concurrency` |
| E006 | E | `subflow` 调用图有环且环上无 `max_depth`，或 `max_depth` > 8 |
| E007 | E | 非终止节点没有显式 `next`（`switch`、`human_task` 带 `on_result`、`end`、`fail` 除外）；**不允许按数组顺序隐式流转**（CR-03） |
| E008 | E | CEL 语法错误、类型错误，或调用了被禁函数 |
| E009 | E | 引用了"可能未执行"节点的输出且没有 `has()` 保护 |
| E010 | E | `command` 节点缺 `idempotency_key`（能力声明 `idempotency: none` 时反过来：填了就报错） |
| E011 | E | `human_task.on_timeout.action` 不在 `escalate|reject|manual` |
| E012 | E | `agent` 节点缺 `budget` 任一项、缺 `output_schema`、缺 `on_failure`，或输出 Schema 无 `confidence` |
| E013 | E | 引用的 capability、agent、schema、form、template 不存在或版本不可解析 |
| E014 | E | 节点或流程引用了发布者没有权限使用的 capability（拒绝优先） |
| E015 | E | Agent 节点之后的第一个分支决策不是 `switch` 或带 `on_result` 的人工任务（防止 F2 的变相实现） |
| W001 | W | `capability` 节点无 `retry` 且能力声明可重试 |
| W002 | W | 存在 `command` 节点无 `compensate`（不可逆），需要审批策略 |
| W003 | W | `switch` 的 `default` 指向 `fail` |
| W004 | W | `wait.signal` 没有任何已知发送方 |

每条规则必须有三类测试：通过样例、违规样例、以及违规样例的错误信息包含规则编码。样例放 `internal/workflow/dsl/testdata/<编码>/`。

## 7. JSON Schema 约定

- 文件：`schemas/flow.schema.json`，Draft 2020-12。
- 由 P0.1 产出。**字段表（第 3 至 5 节）是规范来源，Schema 与其逐字段一一对应**；CI 增加一个测试，从字段表样例读取合法与非法 Flow 文件，断言 Schema 的判定与预期一致。
- 节点用 `oneOf` 加 `type` 判别；所有对象 `additionalProperties: false`（**未知字段一律拒绝**，对应 bald J7、J8）。

顶层骨架：

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://lantai.local/schemas/flow.schema.json",
  "type": "object",
  "additionalProperties": false,
  "required": ["apiVersion", "kind", "metadata", "triggers", "nodes"],
  "properties": {
    "apiVersion": { "const": "flow/v1" },
    "kind": { "const": "Flow" },
    "metadata": {
      "type": "object",
      "additionalProperties": false,
      "required": ["name"],
      "properties": {
        "name": { "type": "string", "pattern": "^[a-z][a-z0-9-]{1,62}$" },
        "version": { "type": "integer", "minimum": 1 }
      }
    },
    "triggers": { "type": "array", "minItems": 1, "items": { "$ref": "#/$defs/trigger" } },
    "inputs": { "type": "object" },
    "nodes": { "type": "array", "minItems": 1, "items": { "$ref": "#/$defs/node" } }
  },
  "$defs": {
    "duration": { "type": "string", "pattern": "^[0-9]+(ms|s|m|h|d)$" },
    "nodeId": { "type": "string", "pattern": "^[a-z][a-z0-9_]{0,63}$" },
    "onTimeoutAction": { "enum": ["escalate", "reject", "manual"] },
    "node": {
      "oneOf": [
        { "$ref": "#/$defs/capabilityNode" },
        { "$ref": "#/$defs/agentNode" },
        { "$ref": "#/$defs/switchNode" },
        { "$ref": "#/$defs/humanTaskNode" },
        { "$ref": "#/$defs/waitNode" },
        { "$ref": "#/$defs/loopNode" },
        { "$ref": "#/$defs/mapNode" },
        { "$ref": "#/$defs/parallelNode" },
        { "$ref": "#/$defs/subflowNode" },
        { "$ref": "#/$defs/codeNode" },
        { "$ref": "#/$defs/transformNode" },
        { "$ref": "#/$defs/channelNode" },
        { "$ref": "#/$defs/endNode" },
        { "$ref": "#/$defs/failNode" }
      ]
    }
  }
}
```

各 `*Node` 的 `$defs` 按第 5 节字段表逐项生成，必填项、枚举和上限与表中一致。

## 8. 对 B2 场景 A 流程文件的校对

按上述规则逐条对照 B2 场景 A（仅限我读到的部分）：

| 节点 | 结论 |
|---|---|
| `ack`、`parse`、`review`、`manual_review` | 含显式 `next`，通过 E007 |
| `review` | 预算四项齐全，有 `output_schema` 与 `on_failure`，通过 E012；`output_schema` 文件须含 `confidence` |
| `route` | 有 `default`，通过；其前驱是 Agent 节点，满足 E015 |
| `legal_approval` | `on_timeout.action: escalate` 合法；有 `on_result`，通过 E007 |
| `write_back` | 有 `idempotency_key` 与 `compensate`，通过 E010、W002 不触发 |
| `notify` | 属副作用节点，需补 `idempotency_key`（规则 E010 适用于 `channel.reply`） |

我只读到 `write_back` 的 `compensate` 开头，其后的 `notify` 与 `end` 部分没读到，上表对这部分不下结论。

## 9. 对 C15 的联动修订（L1，随本包一并生效）

| C15 位置 | 修订 |
|---|---|
| §1 目录树 | `schemas/` 下增加 `flow.schema.json`；`internal/workflow/dsl/testdata/` 为静态检查样例目录 |
| §3 F8 | 增加"唯一白名单例外：`ClaimTasks`（注释标记 `tenant-isolation: cross-tenant-by-design`）" |
| §3 F6 | 补充 `map` 的 `max_items`、`max_concurrency`，与 E005 对齐 |
| §5.2 `ScheduleTask` | 增加 `IterationKey string`，与 `tasks.iteration_key` 对齐 |
| §7.2 | `TestStaticCheck` 拆为按规则编码的子测试 |

---

## 10. 下一步

1. 你回复：Q1、Q2（B1 §0.3）、第 0.2 节的 5 项不一致、CR-01 至 CR-04 是否批准、架构文档 §16.1 是否以 C15 为准。
2. 我交付 B2 下半部分：C6 Capability 契约、C7 插件协议 `.proto`、C8 渠道网关规范（含飞书映射）、C9 OpenAPI、C10 事件与日志 Schema，以及 `cp.*`、`aud.*` 字段级 DDL。
3. 团队在 P0 的 CI 里跑 `migrate up`、`sqlc generate`、Schema 校验，把报错贴回，我据此修订 C4、C5。
4. 你批准后，M0（2026-12-13）冻结契约，进入 P0.1。
