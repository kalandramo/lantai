# AGENTS.md — 写代码前必读，优先级高于你的常识判断

本文件是 C15《代码仓库分层骨架与实现护栏规范》的压缩版。完整理由见 `docs/c15-repo-guardrails.md`。
这里列的是**不可协商**的硬规则。写代码前，先确认你要做的事不在下面的禁止清单里；
拿不准就停下，不要"合理化"后继续写。

## 0. 你在哪一层

打开 `docs/c15-repo-guardrails.md` 第 2 节的服务映射表，确认你要改的功能属于哪个 `internal/<domain>`。
不确定就先问，不要猜。

## 1. 十五条硬规则（违反任何一条，PR 直接打回）

1. `internal/workflow/interpreter` 不能有任何 IO：不准 import `database/sql`、`net/http`、`pgx`；
   时间只能用注入的 `Clock`，不准 `time.Now()`。
2. 工作流的分支走向只能来自 DSL 里的 `switch`/`when`/`on_result`，不能从 Agent 节点的输出
   直接读一个字段当 goto 目标。
3. 任务执行和状态迁移必须在同一个数据库事务里。
4. Agent 调用任何能力必须经过 `internal/capability/broker.Broker` 接口，不准直接 import
   `internal/capability/connector` 或直接发 HTTP。
5. 新增有副作用的 Capability（`side_effect: command`）必须声明 `idempotency` 和 `compensate`，
   没有 `compensate` 则 `risk` 不能低于 `medium` 且必须 `requires_approval: true`。
6. `loop` 必须有 `max_iterations`（≤100），`map` 必须有 `max_items`（≤1000）和 `max_concurrency`（≤50）。
7. 需要租户、预算、策略信息的函数，参数只能是 `context.Context`，内部调用
   `execctx.FromContext`，不准单独传 `tenantID string` 之类的参数。
8. 任何业务数据查询必须带 `tenant_id` 条件。有限的平台级例外是任务领取（`ClaimTasks`）、
   workflow scheduler 对 cp.tenants 租户调度元数据及行内轮转状态的读取，以及 `internal/platform`
   Capability Catalog 对全局 `cp.capabilities` 的精确只读查询。例外查询必须在查询上方写
   `-- tenant-isolation: cross-tenant-by-design`。scheduler 只能读取调度所需字段；Catalog 只能按
   name/version 读取 manifest/kind，不得读取租户业务数据。租户私有能力必须从 `cp.tenant_capabilities`
   显式按 tenant_id 查询并受 RLS 保护；同一引用同时命中全局与租户记录时必须拒绝。所有 Run、task、
   timer、signal、event、outbox 查询仍须逐租户过滤并受 RLS 保护。
9. 沙箱新建实例的网络策略默认必须是 `DenyAll`。未经扫描通过（`scan_status=passed`）
   的插件包不能进入 `active` 状态。
10. `human_task` 的 `on_timeout.action` 枚举只能是 `escalate`、`reject`、`manual`，不能是 `approve`。
11. 业务规则（风险判断、审批路由）不准写进 `cmd/` 或 `pkg/`，只能在 `internal/<domain>` 里。
12. 所有服务进程必须通过 `appspec.json` + bald 的 Provider 装配启动，不准在
    `internal/platform` 之外手写 `http.ListenAndServe`/`grpc.NewServer`。
13. proto 字段不能"为将来预留"，用不到的字段不要加。
14. `FlowVersion`、`AgentVersion`、`CapabilityManifest` 一旦发布只能追加新版本，
    对应数据库表只允许 INSERT，不准 UPDATE/DELETE 已发布记录。
15. 渠道网关内核（`internal/channel/gateway`）不准出现 `feishu` 字样或飞书 SDK 的 import，
    飞书专属代码只能在 `internal/channel/feishu`。

## 2. 包依赖方向（写代码前看你要 import 的包在不在允许列表里）

完整矩阵见 C15 §4 和 `tools/depcheck/depmatrix.yaml`（机器会检查，这里只给记忆口诀）：

- `workflow/interpreter` 只能依赖 `execctx` 和 `workflow/dsl`。不能被反向 import，自己也不能多依赖任何东西。
- `agent/runtime` 不能依赖 `capability/connector`，只能依赖 `capability/broker` 的接口。
- `channel/gateway` 不能依赖任何具体渠道包；`channel/feishu` 依赖 `channel/gateway`，方向不能反。
- 只有 `internal/platform` 可以同时依赖多个业务域，其余业务域之间互相依赖一律通过接口。
- 跑不过就是跑不过：`make dep-check` 失败不接受"先合并再修"。

## 3. 提交前自检（本地跑一遍，比 CI 失败重跑快）

```bash
make structure-check   # 新文件是否落在允许的目录
make dep-check          # import 方向是否违规
make tenant-isolation-check   # SQL 查询是否漏了 tenant_id
make capability-lint     # 新/改的 Capability manifest 是否合规
make lint                # golangci-lint，含禁止函数调用扫描
make test                # 单测，含解释器属性测试、崩溃注入
```

## 4. 发现文档和你要写的代码对不上

停下，不要自己决定"大概是这个意思"。在 PR 描述里写清楚冲突点，按 A5 提变更单，
等确认后再继续。架构文档 > C15 > ADR > 具体契约文档细节，这是唯一的裁决顺序，
不是谁的代码先写出来谁说了算。

## 5. 本机开发环境协作约定

1. 飞书测试应用的凭证和相关配置已经写入用户的 zsh 环境变量。需要真实飞书联调时，直接读取现有环境配置，不要重复向用户索要或确认这些信息。不得在日志、提交、文档示例或回复中输出凭证值。
2. S3/Vault 联调使用本机开发容器。Agent 可以自行启动、停止和检查这些容器；本机开发环境的认证信息已经配置，可从现有 zsh 环境或项目本地配置读取，不要重复向用户索要。不得把认证信息写入仓库或提交记录。
3. 飞书 Webhook 的真实平台验证需要公网可访问的 IP 或隧道。本机没有公网入口时，不要重复要求用户配置或声称已完成真实 Webhook 联调；本机使用长连接验证，Webhook 只做本地协议与 Host 测试，真实 Webhook 验证留到具备公网入口的部署环境。

## 6. 项目契约与事实来源

- 项目工程契约索引是 `spec/index.md`；长期规格、验收契约、架构决策和工作记录分别归属 `spec/spec/`、`spec/acceptance/`、`spec/adr/`、`spec/logs/`。
- 架构与分层的事实来源是 `docs/a1-architecture.md`、`docs/b2-upper-contracts.md`、`docs/b2-lower-contracts.md` 和 `docs/c15-repo-guardrails.md`；现有 `docs/changes/` 与 `docs/decisions-log.md` 保存变更和历史决策。
- 代码行为以 Go/TypeScript/SQL/proto 源码为准；数据库结构以 `migrations/` 为准；SQL 生成物以 `sqlc.yaml` 和 `make sqlc-generate` 为准；协议生成物以 `buf.yaml`、`buf.gen.yaml` 和 `make gen` 为准；服务装配以 `appspec.json` 和 Bald 生成物为准。
- 面向用户和贡献者的文档归属 `docs/`；`docs/` 不承载一次开发运行的临时状态。`.dev/` 只保存 dev/loop 门禁和切片状态，必须被 Git 忽略。
- 文档中的状态必须标为“已实现并验证”“已决定但未完成”“计划中”或“未验证”；没有代码、测试或人工步骤证据的内容不得写成已支持。
- 代码仓与公共文档仓分离：代码事实来源是 github.com/kalandramo/lantai，公共网站仓是 github.com/kalandramo/lantai-docs。文档仓通过定时任务和可选的 repository_dispatch 按提交 SHA 自动同步 README.md、CHANGELOG.md（存在时）和 docs/**/*.md；同步清单位于文档仓 data/source-manifest.json。行为变更仍必须在代码仓同一变更中更新对应规格或验收契约；发布信息只有在真实 GitHub Release 产生后才能写入发布文档。
