# 护栏包 v1.0：AGENTS.md · 依赖与结构检查 · CI 门禁 · 仓库骨架脚手架

版本：v1.0　｜　日期：2026-12-05　｜　前置：C15 代码仓库分层骨架与实现护栏规范、B2 契约包（上/下）

## 摘要

C15 定义了规则，这个包把规则变成仓库里能跑的东西。四类交付：

1. **AGENTS.md**：压缩版硬规则，放仓库根目录，任何 AI 代理打开仓库第一件事读它，不用先理解整份架构文档才知道边界在哪。
2. **三个检查工具**（`tools/depcheck`、`tools/structurecheck`、`tools/tenantcheck`、`tools/capabilitylint`，共四个）：纯 Go 源码，`go run` 即可用，CI 里跑。这是"盯死"的机器部分，人工评审清单只兜底机器查不出来的。
3. **CI 接线**：三个 workflow 文件，把上面的工具和 `buf`、`sqlc`、`golangci-lint` 串起来，PR 不过全绿不能合并。
4. **契约实体化**：C5/C6/C7 里嵌在文档里的 JSON Schema、proto、DDL，现在拆成仓库里的真实文件；`scripts/scaffold.sh` 一次性建出 C15 §1 的目录骨架，带最关键的几个 stub（`execctx`、`interpreter.Next` 签名、`broker.Broker` 接口），防止第一批代码从一张空目录树开始各写各的。

**没有做的事**：我没有运行这些代码（没有 Go 环境、没有 PG、没有 buf）。第一次 `go build`、`go vet`、`migrate up` 报的错，贴回来我改。`depmatrix.yaml`、`structurecheck` 的 allow-list 要和 C15 §4 依赖矩阵保持同步，以后改矩阵先改这两处。

---

## 0. 文件落盘对照表

把下面每个代码块复制成仓库里对应路径的文件。标 **【新】** 的是这次新增、C15 里只提到名字没给内容的；标 **【实体化】** 的是 B2 里已经写过文字版、这次变成独立文件。

| 路径 | 内容来源 | 状态 |
|---|---|---|
| `AGENTS.md` | 本文档 §1 | 新 |
| `Makefile` | §2 | 新 |
| `.golangci.yml` | §3 | 新 |
| `tools/depcheck/main.go`、`tools/depcheck/depmatrix.yaml` | §4 | 新 |
| `tools/structurecheck/main.go`、`tools/structurecheck/allowlist.yaml` | §5 | 新 |
| `tools/tenantcheck/main.go` | §6 | 新 |
| `tools/capabilitylint/main.go` | §7 | 新 |
| `.github/workflows/lint.yml`、`test.yml`、`contract-check.yml` | §8 | 新 |
| `.github/PULL_REQUEST_TEMPLATE.md` | §9 | 新 |
| `buf.yaml`、`buf.gen.yaml`、`sqlc.yaml` | §10 | 新 |
| `proto/events/v1/channel.proto`、`proto/events/v1/envelope.proto`、`proto/plugin/v1/plugin.proto` | §11，内容取自 B2 下 C7/C8/C10 | 实体化 |
| `schemas/flow.schema.json`、`schemas/capability.schema.json` | §12，内容取自 B2 上 C5 §7、B2 下 C6 §3 | 实体化 |
| `migrations/0001_wf_core.up.sql`/`.down.sql` 等四组 | §13，内容取自 B2 上 C4、B2 下 第六部分 | 实体化 |
| `scripts/scaffold.sh` | §14 | 新 |
| `go.mod`（片段） | §15 | 新 |

---

## 1. `AGENTS.md`（仓库根目录）

```markdown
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
8. 任何数据库查询必须带 `tenant_id` 条件。唯一例外是任务领取（`ClaimTasks`），
   必须在查询上方写注释 `-- tenant-isolation: cross-tenant-by-design` 才能通过检查。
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