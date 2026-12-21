# C15 代码仓库分层骨架与实现护栏规范

版本：v1.0　｜　日期：2026-12-05　｜　前置基线：《企业智能体平台架构设计文档》v1.0（已评审认可）、《B1 管理与需求包》v1.0

## 摘要

本文档是写给**负责生成或评审代码的 AI/人**的唯一施工图。它不是设计文档的复述，而是把架构文档第 5、6、7、9、10 节的决策，翻译成**具体到目录、文件、函数签名、禁止事项**的硬约束。

目标：任何一批代码提交前，评审者（人或 CI）只需对照本文档第 3 节「禁止事项清单」和第 7 节「批次验收门禁」逐条打勾，不需要重新理解架构意图就能判断这批代码有没有跑偏。

三条总纲：

1. **目录即边界**：一个目录只能依赖本文档「依赖矩阵」（第 4 节）中列出的目录，反向依赖或跨层依赖在 CI 里直接判红。
2. **接口先于实现**：第 5 节给出的 Go interface 是契约，任何实现必须满足它；新增能力不得绕开这些接口直接拼 SQL、直接发 HTTP。
3. **每个节点类型、每个状态迁移、每个持久化表都已经在架构文档里定义过**，本文档不重新设计，只负责「落在哪个文件、哪个函数」。生成代码时发现与架构文档冲突，必须停下来提变更单（A5），不得自行"合理化"。

---

## 1. 仓库总览

### 1.1 仓库形态

Monorepo，单一 Go module，前端另开子目录以 npm workspace 管理。仓库根即 Go module 根。

```text
lantai/
├── go.mod                          # module github.com/kalandramo/lantai；bald 依赖固定到明确 tag，不跟踪 main
├── go.sum
├── appspec.json                    # bald 装配声明（见 C2 ADR-D1-bald）
├── Makefile                        # 统一入口：make lint / make test / make gen
├── buf.yaml / buf.gen.yaml         # proto lint 与生成配置
├── sqlc.yaml                       # 工作流热路径查询生成配置
├── .golangci.yml
├── .github/workflows/              # CI：lint.yml / test.yml / contract-check.yml
├── cmd/                            # 每个可执行文件一个目录，极薄，只做装配与启动
│   ├── lantai-api-gateway/
│   ├── lantai-channel-gateway/
│   ├── lantai-control-plane/
│   ├── lantai-workflow-engine/
│   ├── lantai-agent-runtime/
│   ├── lantai-capability-broker/
│   ├── lantai-plugin-host-manager/
│   ├── lantai-sandbox-manager/
│   ├── lantai-egress-proxy/
│   ├── lantai-build-service/
│   ├── lantai-audit-service/
│   └── harness/                    # 开发模式单进程聚合（serve --all）
├── internal/                       # 平台内核业务代码，禁止被仓库外 import
│   ├── bootstrap/                  # bald gen app 生成的装配粘合文件（assemble.gen.go，owned，不手改）
│   ├── workflow/                   # 工作流引擎（C5、C4 §运行态表）
│   │   ├── dsl/                    # DSL 解析、Schema 校验、静态检查
│   │   ├── interpreter/            # 纯函数解释器 Next(state, event) → []Command
│   │   ├── engine/                 # 任务领取、租约、调度循环（副作用层）
│   │   ├── store/                  # pgx+sqlc 生成代码，仅本包可 import pgx（热路径，绕过 bald/store，见 ADR-12）
│   │   └── port/                   # Workflow Port 强制边界，Temporal 为首个生产 adapter（G2 决议）
│   ├── agent/                      # Agent Runtime（C12，待交付）
│   │   ├── runtime/                # 上下文投影、工具三道关、预算扣减
│   │   ├── modelrouter/            # 模型路由与计量
│   │   └── eval/                   # 评测集与准确率度量
│   ├── capability/                 # Capability Gateway（C6）
│   │   ├── catalog/                # 能力目录、版本、Schema
│   │   ├── broker/                # 鉴权、幂等、限流、审计调用（口头讨论时注意与 bald pkg/broker 区分，import 路径不冲突）
│   │   └── connector/              # 内置连接器实现（http、db、mail、file）
│   ├── channel/                    # 渠道网关内核（C8）
│   │   ├── gateway/                # 去重、验签、标准事件模型
│   │   └── feishu/                 # 飞书适配器（P0/P1 唯一交付的渠道）
│   ├── controlplane/               # 租户、RBAC、策略、密钥、预算、插件仓库元数据；经 bald store + contrib/store-gorm 访问 cp.*（ADR-12）
│   ├── sandbox/                    # 沙箱管理（C11，待交付）
│   │   ├── manager/                # 池、预热、配额、回收
│   │   ├── gvisor/                 # gVisor 后端
│   │   └── egressproxy/            # 出站代理
│   ├── plugin/                     # 插件协议与宿主（C7）
│   │   ├── protocol/               # 进程外协议定义（基于 buf 从 proto/plugin/v1 生成）
│   │   ├── host/                   # Plugin Host Manager
│   │   └── denorun/                # Deno/TS 宿主
│   ├── audit/                      # 审计事件接收、哈希链、导出（C10 §审计日志）
│   ├── execctx/                    # ExecContext 的唯一定义与传播校验（架构文档 §5.3）；Inject 同步写入 bald contextx 标准键
│   └── platform/                   # bald 装配粘合层：Provider、Component、appspec 绑定
├── pkg/                            # 仅供仓库内多个 internal 包共享的纯工具（零业务语义）
│   └── cel/                        # CEL 表达式求值封装（沙箱化、超时、禁止的函数清单）
├── proto/                          # .proto 单一真相源（事件、插件协议、API）
│   ├── events/v1/                  # package events.v1：ChannelEvent
│   ├── audit/v1/                   # package audit.v1：Envelope
│   ├── plugin/v1/                  # package plugin.v1
│   └── api/v1/
├── migrations/                     # SQL 迁移，严格编号，向前兼容两个版本
├── sdk/
│   └── typescript/                 # 官方 TS SDK：Code Node、Connector、Channel Adapter 基类
├── web/
│   └── console/                    # React 设计器与控制台（TypeScript）
├── deploy/
│   ├── helm/
│   └── compose/                    # 开发模式 docker-compose（PG、NATS、对象存储）
├── schemas/                        # JSON Schema：DSL、AgentDef output_schema、表单
├── docs/                           # 本文档体系（A/B/C/D/E 全部 markdown）
├── spec/                           # 工程契约：idea/spec/acceptance/adr/logs
│   ├── idea/
│   ├── spec/
│   ├── acceptance/
│   ├── adr/
│   └── logs/
└── test/
    ├── chaos/                      # 崩溃注入、10 万 Run 压测程序
    └── e2e/                        # 场景 A/B/C 端到端用例
```

### 1.2 这张目录树的强制性

- 新建顶层目录必须走 A5 变更单，L2 起评审。`spec/` 已由 P0-CR-33 登记为工程契约目录；其下五个职责目录不得混用。
- `internal/<domain>` 下的子目录划分**是契约的一部分**：新增子目录可以（L2），但不能把 `engine` 的职责塞进 `interpreter`（那是 L3，破坏纯函数边界）。
- `internal/bootstrap/` 是 bald `gen app` 的生成产物（owned 文件，manifest 内 `DO NOT EDIT`），禁止手改；改 `appspec.json` 后用 `bald gen app --adopt` 重新生成，`--check` 必须零差异。**在 bald 的 R-2（`layout.apiserver_dir` 路径穿越未修复）关闭前，生成后必须人工看 diff，不得直接信任 `--check` 通过。**
- 任何 PR 如果在非上述目录新建 `.go` 文件（例如仓库根直接放业务代码、在 `cmd/` 里写业务逻辑），CI 的目录结构检查（第 7.2 节）直接拒绝。

## 2. 分层与服务到目录的映射

架构文档 §5.2 定义了 12 个服务，下表是服务到本仓库目录、到二进制的精确映射，杜绝"代码该放哪"的模糊判断。

| 服务（架构文档 §5.2） | 对应 `internal/` 目录 | 对应 `cmd/` 二进制 | 对外协议 |
|---|---|---|---|
| api-gateway | 无独立 internal 包；仅做路由与中间件装配，业务逻辑在下游服务 | `cmd/lantai-api-gateway` | REST + Connect RPC |
| channel-gateway | `internal/channel/gateway`、`internal/channel/feishu` | `cmd/lantai-channel-gateway` | Webhook 入站；本地开发可选平台长连接；内部 gRPC 出站 |
| control-plane | `internal/controlplane` | `cmd/lantai-control-plane` | 内部 gRPC |
| workflow-engine | `internal/workflow/*` | `cmd/lantai-workflow-engine` | 内部 gRPC（Trigger 接收、Run 查询） |
| agent-runtime | `internal/agent/*` | `cmd/lantai-agent-runtime` | 内部 gRPC（Capability 子类型 `agent.invoke`） |
| capability-broker | `internal/capability/*` | `cmd/lantai-capability-broker` | 内部 gRPC |
| plugin-host-manager | `internal/plugin/host` | `cmd/lantai-plugin-host-manager` | 内部 gRPC + Unix socket 到插件进程 |
| sandbox-manager | `internal/sandbox/manager`、`internal/sandbox/gvisor` | `cmd/lantai-sandbox-manager` | 内部 gRPC |
| egress-proxy | `internal/sandbox/egressproxy` | `cmd/lantai-egress-proxy` | HTTP CONNECT 代理 |
| build-service | `internal/plugin/host`（构建子命令）+ 独立沙箱调用 | 暂并入 `cmd/lantai-build-service` | 内部 gRPC |
| audit-service | `internal/audit` | `cmd/lantai-audit-service` | 内部 gRPC + 导出 API |
| web-console | `web/console` | 无 Go 二进制 | 调 api-gateway |

**开发模式**：`cmd/harness` import 前 7 个服务的 Provider，用 bald 的 `app.MustRun` 在单进程内按 appspec 的多 Component 形态装配。`cmd/harness` 本身不写一行业务逻辑，只做 import 和 Provider 列表拼装——任何业务代码写进 `cmd/harness/main.go` 都视为违规。

---

## 3. 禁止事项清单（CI 与人工评审双重把关）

这是评审时第一眼要查的清单，按严重程度排列。**标为【阻断】的在 CI 直接失败，不允许人工豁免合并；标为【评审否决】的需要评审者明确判断并在 PR 留言说明。**

| # | 禁止事项 | 严重级 | 对应检查 |
|---|---|---|---|
| F1 | `internal/workflow/interpreter` 包内出现任何 IO（网络、磁盘、系统时钟 `time.Now()` 未经注入、数据库调用） | 阻断 | `internal/docscheck` 风格的 AST 扫描：禁止 import `database/sql`、`net/http`、`pgx`、`math/rand`；解释器不读系统时钟（CR-10），所有时间取自 `Event.OccurredAt`，`time.Now()` 被 forbidigo 在 `internal/workflow/interpreter/` 阻断；ID 生成一律为确定性字符串键，engine 负责用 `uuid.NewSHA1` 做单向映射（CR-14），禁止在解释器内 import `github.com/google/uuid` 或任何 uuid 包 |
| F2 | 工作流解释器直接根据 Agent 节点输出决定下一个节点，而不经过 `switch`/`when` 表达式 | 阻断 | 代码评审 + 单测：验证 DSL 中所有 `goto`/`next` 只能源自 `route`/`switch` 节点或显式 `next` 字段，不接受从 agent 节点配置直接读取「模型决定分支」字段 |
| F3 | 在 `internal/workflow/engine` 的任务执行与状态迁移之间**不在同一事务**内写 `run_events`/`runs`/`tasks`/`outbox` | 阻断 | 集成测试：Testcontainers 起 PG，kill -9 worker 中途，断言恰好一次效果 |
| F4 | Agent 节点（`internal/agent/runtime`）发起的能力调用绕开 `internal/capability/broker`，直接 import 连接器包或直接发 HTTP | 阻断 | 包依赖矩阵检查（第 4 节）；`internal/agent` 禁止 import `internal/capability/connector` |
| F5 | 新增有副作用的 Capability（`side_effect: command`）没有声明 `idempotency_key` 处理逻辑或没有声明 `compensate` | 阻断 | Capability 注册时的 Schema 校验（C6），CI 跑 `make capability-lint` |
| F6 | 循环节点（`loop`）或子流程递归没有声明 `max_iterations`/深度上限 | 阻断 | DSL 静态检查（`internal/workflow/dsl`），发布前拒绝 |
| F7 | `ExecContext` 的字段在跨包/跨服务调用中被静默丢弃（例如只透传 `TenantID` 不透传 `Budget`、`PolicyVer`） | 阻断 | `internal/execctx` 提供唯一的 `Inject(ctx, ec) (context.Context, error)`、`FromContext(ctx) (ExecContext, error)` 与 `Propagate(ctx) (context.Context, context.CancelFunc, error)`；任何手写 `context.WithValue` 直接操作这些字段的代码，lint 规则禁止 |
| F8 | 业务数据库查询遗漏 tenant_id 条件（包括工作流引擎热路径与控制面 CRUD 两条路） | 阻断 | workflow store 与 bald/store 的查询必须经统一闸门校验；CI 跑 make tenant-isolation-check。ClaimTasks、internal/platform scheduler 对 cp.tenants 调度候选/权重列的指定读取，以及 internal/platform Capability Catalog 对 cp.capabilities 按 name/version 读取 manifest/kind 的只读查询，可用逐查询 cross-tenant-by-design 注释；Catalog 对 cp.tenant_capabilities 的查询仍须显式 tenant_id 且受 RLS 保护。例外不得读取租户业务数据。所有其它查询必须带当前 tenant 条件并受 RLS 保护。 |
平台级 workflow scheduler 例外依据 A1 §16.3 与 A5 P0-CR-10：只读取 cp.tenants 的 active 租户 ID、状态、scheduler_weight 与 scheduler_current_weight；每个租户的持久调度状态随 cp.tenants 行存储。调度选择事务提交后，timer、signal、Run、event、task、outbox 等业务访问必须在单租户 ExecContext 下进行。
| F9 | 沙箱默认允许出站网络，或构建产物未经扫描即被加载执行 | 阻断 | `internal/sandbox/manager` 的默认配置测试：新建沙箱实例的 `NetworkPolicy` 零值必须是 `DenyAll` |
| F10 | 审批（`human_task`）节点的超时策略默认值是"自动通过" | 阻断 | DSL Schema 的 `on_timeout.action` 枚举不包含 `approve`，只有 `escalate`/`reject`/`manual` |
| F11 | 在 `internal/*` 之外的目录（`cmd/`、`pkg/`）出现业务规则判断（例如风险等级计算、审批路由逻辑） | 评审否决 | 人工评审；`cmd/` 下文件行数超过 80 行即触发复查（经验阈值，非硬指标） |
| F12 | Go 服务进程不通过 `appspec.json` + bald Provider 装配，自行手写 main 函数做 HTTP/gRPC server 初始化 | 评审否决（见 ADR-D1-bald 决议后为阻断） | `internal/platform` 之外出现 `http.ListenAndServe`/`grpc.NewServer` 直接调用 |
| F13 | 新增 proto 字段用于"将来可能需要"（预留字段） | 阻断 | buf breaking + 人工评审；对照 A5.4（bald J8 同一原则） |
| F14 | TS Code Node 或连接器代码在 `sdk/typescript` 之外的地方重新实现 Capability 调用协议 | 评审否决 | 代码评审；协议只能来自 `proto/plugin/v1` 生成的客户端 |
| F15 | 流程版本（FlowVersion）被原地修改而非追加新版本 | 阻断 | `internal/workflow/store` 的 `FlowVersion` 表只允许 INSERT，禁止 UPDATE/DELETE（数据库权限 + 代码双重限制） |
| F16 | 渠道网关内核（internal/channel/gateway）出现具体渠道的 import 或 feishu 字样 | 阻断 | .golangci.yml depguard 规则 channel-gateway-must-stay-generic；tools/depcheck 矩阵中 channel/gateway 的 allow 不含 channel/feishu |

---

## 4. 包依赖矩阵（禁止反向与跨层依赖）

下表的行是「这个包」，列是「允许 import 的包」。空白格表示禁止。CI 用 `go list -deps` 结合本表生成的 allow-list 做比对（参照 bald 的 `.arch.json` 做法），任何未登记的依赖边在 PR 里判红。

| 包 \\ 允许依赖 | execctx | workflow/dsl | workflow/interpreter | workflow/engine | workflow/store | capability/broker | capability/connector | agent/runtime | channel/gateway | sandbox/manager | platform（bald 粘合） |
|---|---|---|---|---|---|---|---|---|---|---|---|
| workflow/dsl | ✓ | — | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ |
| workflow/interpreter | ✓ | ✓ | — | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ |
| workflow/engine | ✓ | ✓ | ✓ | — | ✓ | ✓（通过接口） | ✗ | ✓（通过接口） | ✗ | ✗ | ✗ |
| workflow/store | ✓ | ✗ | ✗ | ✗ | — | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ |
| capability/broker | ✓ | ✗ | ✗ | ✗ | ✗ | — | ✓ | ✗ | ✗ | ✗ | ✗ |
| capability/connector | ✓ | ✗ | ✗ | ✗ | ✗ | ✗ | — | ✗ | ✗ | ✗ | ✗ |
| agent/runtime | ✓ | ✗ | ✗ | ✗ | ✗ | ✓（通过接口） | ✗ | — | ✗ | ✗ | ✗ |
| channel/gateway | ✓ | ✗ | ✗ | ✓（发 Trigger） | ✗ | ✗ | ✗ | ✗ | — | ✗ | ✗ |
| sandbox/manager | ✓ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | ✗ | — | ✗ |
| platform | ✓ | ✗ | ✗ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — |

关键解读：

- **`workflow/interpreter` 是全仓依赖最少的包**：只能 import `execctx` 和 `workflow/dsl`，连 `workflow/engine` 都不能反向 import 它之外的任何东西。这是架构文档 §7.5「解释器是纯函数」的硬约束落地。
- **`agent/runtime` 不能直接 import `capability/connector`**：必须通过 `capability/broker` 暴露的接口（第 5.3 节）调用能力，这是 F4 的依赖矩阵版本。
- **只有 `platform` 包可以同时依赖几乎所有业务域**：因为它是 bald 装配粘合层，负责把各域的 Provider 拼进 `appspec.json` 声明的 Component 树。业务域之间互相依赖一律通过接口，不允许「域 A import 域 B 具体实现」。
- 新增一条依赖边，必须在 PR 描述里写明「为什么需要」，并更新本表（走 A5 L2）。
- `workflow/engine` 是唯一允许同时依赖 `workflow/dsl` 与 `workflow/interpreter` 的包：
  DSL→IR 的编译（compile.go）只在此发生，interpreter 与 dsl 互不感知（CR-11）。

---

## 5. 核心接口契约（代码必须实现、不得绕开）

以下 Go interface 是「跑偏」检测的第二道闸门：生成代码时，新实现必须满足接口签名；评审时，先看是否复用了已有接口而不是新开一套。

### 5.1 `internal/execctx`

```go
package execctx

// ExecContext 字段定义见架构文档 §5.3，此处只定义存取方式，不重复字段表。
type ExecContext struct {
    TenantID    string
    WorkspaceID string
    Principal   Principal
    RunID       string
    NodeID      string
    Attempt     int
    TraceID     string
    Budget      BudgetLease
    PolicyVer   string
    DataClass   DataClass
    Deadline    time.Time
}

// Inject 把 ExecContext 整体写入 context，并同步写入 bald contextx 的标准键
// （WithTenantID / WithUserID / WithTraceID，见 ADR-12 v2）。
// 校验失败返回 error 而不是静默写入：坏的 context 必须在产生处被拒绝。
func Inject(ctx context.Context, ec ExecContext) (context.Context, error)

// MustInject 仅供装配期与测试使用；运行时请求路径一律用 Inject 并处理 error。
func MustInject(ctx context.Context, ec ExecContext) context.Context

// FromContext 取出 ExecContext，缺失或 Run 级必填字段不全返回 ErrIncompleteContext。
func FromContext(ctx context.Context) (ExecContext, error)

// NodeFromContext 在 FromContext 之上额外要求 RunID/NodeID/Attempt 齐全。
func NodeFromContext(ctx context.Context) (ExecContext, error)

// WithNode 从 Run 级上下文派生节点级上下文，attempt 从 1 起。
func WithNode(ctx context.Context, runID, nodeID string, attempt int) (context.Context, error)

// Propagate 为新 goroutine 派生上下文：保留 ExecContext 与 Deadline，
// 切断父 ctx 的取消信号。调用方必须 defer cancel()。
func Propagate(ctx context.Context) (context.Context, context.CancelFunc, error)

// WithPlatformIdentity 显式标记跨租户视图，只允许平台运维接口调用。
func WithPlatformIdentity(ctx context.Context) context.Context

var (
    ErrIncompleteContext = errors.New("execctx: incomplete exec context")
    ErrNotNodeScope      = errors.New("execctx: exec context is not node-scoped")
)
```

### 5.2 `internal/workflow/interpreter`

```go
package interpreter

// Next 是整个工作流引擎的数学核心：纯函数，无 IO，可被属性测试穷举。
// state：当前 Run 的全部已知状态（节点输出索引、变量绑定、当前等待项）。
// event：外部输入（节点执行完成、定时器触发、人工任务提交、信号到达）。
// flowVersion：不可变的流程定义。
// 返回：一组 Command，由 engine 层解释并转化为数据库写入与任务调度，解释器本身不执行它们。
func Next(state RunState, event Event, flowVersion FlowVersion) ([]Command, error)

// Command 是解释器产出的意图，engine 层据此落库/调度，解释器不知道持久化细节。
type Command interface {
    isCommand()
}

// 具体 Command 类型（节选，完整清单见 C5 DSL 规范）：
type ScheduleTask struct{ NodeID string; Input any; RetryPolicy RetryPolicy }
type ScheduleTimer struct{ FireAt time.Time; Payload any }
type CreateHumanTask struct{ NodeID string; Assignee AssigneeSpec; SLA SLASpec }
type EmitOutboxEvent struct{ Type string; Payload any }
type TransitionRunState struct{ NewState RunLifecycleState }
type RequestCompensation struct{ NodeIDs []string } // 逆序
```

**规则（F1、F2 的具体落地）**：

- `Next` 函数禁止 import 任何会产生副作用的包。单元测试必须覆盖「给定同一组 state/event/flowVersion，多次调用结果完全一致」。
- Agent 节点的输出只能出现在 `event.Payload` 里作为数据，解释器读取它仅用于求值 `switch`/`when` 中的 CEL 表达式，**不存在「从 Payload 里读一个字段直接当 goto 目标」的代码路径**。这是 CI 代码评审清单（D6）里的硬性检查项。

### 5.3 `internal/capability/broker`

```go
package broker

// Broker 是 agent/runtime 与 workflow/engine 调用任意 Capability 的唯一入口。
type Broker interface {
    // Invoke 执行一次能力调用。ctx 必须携带完整 ExecContext。
    // idempotencyKey 为空字符串表示该能力声明 idempotency:none，
    // Broker 据此将 max_attempts 收紧为 1（F5 的运行时落地）。
    Invoke(ctx context.Context, capRef CapabilityRef, input json.RawMessage, idempotencyKey string) (Result, error)

    // Compensate 执行某条已成功调用的补偿操作，补偿本身也走幂等与去重。
    Compensate(ctx context.Context, capRef CapabilityRef, originalResult Result) error
}

type CapabilityRef struct {
    Name    string // 如 "doc.parse"
    Version int
}

type Result struct {
    Output     json.RawMessage
    SideEffect SideEffectKind // none | query | command
    AuditRef   string         // 指向 audit 包落下的审计记录
}
```

**规则（F4 的具体落地）**：`internal/agent/runtime` 的工具调用管线只允许依赖 `broker.Broker` 这个接口（通过构造函数注入），不得 import `internal/capability/connector` 下任何具体连接器实现。测试用 mock `Broker` 验证 Agent 的工具三道关（鉴权、Schema 校验、审计）逻辑，不需要起真实连接器。

### 5.4 `internal/plugin/protocol`（进程外协议）

```go
// 由 proto/plugin/v1 生成，此处只列语义约束，字段定义以 .proto 为准（C7）。
type PluginHost interface {
    // Invoke 调用插件暴露的一个能力/节点/适配器方法。
    Invoke(ctx context.Context, req *pluginv1.InvokeRequest) (*pluginv1.InvokeResponse, error)
    // Health 返回插件实例健康状态，供 plugin-host-manager 做路由与排空判断。
    Health(ctx context.Context) (*pluginv1.HealthStatus, error)
    // Drain 通知插件实例进入排空状态，不再接受新调用，已有调用等待完成。
    Drain(ctx context.Context, deadline time.Duration) error
}
```

**规则**：Go 内核与插件之间**只能**通过本协议（Unix socket / gRPC）通信，禁止在 Go 代码里为了"方便"直接 `exec.Command` 调用用户代码或读写插件的本地文件系统（违反 D7 沙箱隔离假设）。

---

## 6. 开发顺序与依赖关系（谁先写，谁等谁）

与《总览》A4.4 关键路径一致，细化到目录级别：

```text
第一批（无前置）：
  internal/execctx           ← 全仓基石，必须第一个合入
  internal/workflow/dsl      ← 依赖 execctx
  proto/events/v1            ← 独立契约，供 C10 消费

第二批（依赖第一批）：
  internal/workflow/interpreter   ← 依赖 dsl
  internal/workflow/store         ← 依赖 execctx，独立于 interpreter
  internal/capability/catalog     ← 独立契约

第三批（依赖第二批）：
  internal/workflow/engine        ← 依赖 interpreter + store
  internal/capability/broker      ← 依赖 catalog
  internal/channel/gateway        ← 依赖 execctx + proto/events

第四批（依赖第三批，可并行）：
  internal/agent/runtime          ← 依赖 broker（接口，不等实现完工）
  internal/capability/connector   ← 依赖 catalog + broker 接口
  internal/channel/feishu         ← 依赖 gateway
  internal/sandbox/*              ← 独立子系统，依赖 execctx

第五批：
  internal/plugin/*               ← 依赖 sandbox + broker
  internal/platform               ← 最后拼装，依赖以上全部的 Provider
```

**规则**：任何 PR 如果在上游批次未合入前就依赖下游尚不存在的具体类型（而非接口），一律要求先定义接口再并行开发（符合架构文档 D2 的"进程外协议、协议先行"精神）。

---

## 7. 批次验收门禁（每次提交代码必须过）

这是第 3 节禁止清单的执行层：把检查项落成具体命令。

### 7.1 结构性检查

| 检查 | 命令 | 失败后果 |
|---|---|---|
| 目录结构合规 | `make structure-check`（校验新文件落在第 1 节目录树允许的位置） | 阻断合并 |
| 包依赖矩阵合规 | `make dep-check`（`go list -deps` 比对第 4 节 allow-list） | 阻断合并 |
| 禁止预留字段 | `buf breaking --against '.git#branch=main'` + proto 字段 diff 人工检查 F13 | 阻断合并 |

### 7.2 行为性检查

| 检查 | 命令 | 覆盖哪些禁止事项 |
|---|---|---|
| 解释器纯函数属性测试 | `go test ./internal/workflow/interpreter/... -run TestProperty` | F1、F2 |
| 崩溃注入（kill worker 中途） | `go test ./test/chaos/... -run TestCrashDuringTaskExecution` | F3 |
| 租户隔离静态扫描 | `make tenant-isolation-check` | F8 |
| Capability Schema 校验 | `make capability-lint` | F5 |
| DSL 静态检查（循环上限、递归深度） | `go test ./internal/workflow/dsl/... -run TestStaticCheck` | F6 |
| 沙箱默认拒绝网络 | `go test ./internal/sandbox/manager/... -run TestDefaultDenyAll` | F9 |
| 审批超时默认值 | `go test ./internal/workflow/dsl/... -run TestHumanTaskTimeoutDefault` | F10 |
| ExecContext 完整性 | `go test ./internal/execctx/... -run TestIncompleteContextRejected` | F7 |

### 7.3 人工评审清单（D6 摘要，评审者逐条打勾）

- [ ] 这批代码是否只在第 1 节目录树允许的位置新增文件？
- [ ] 新增的跨包调用是否都在第 4 节依赖矩阵登记？
- [ ] 有副作用的 Capability 是否都声明了幂等键与补偿（或显式标注不可逆并要求审批）？
- [ ] 是否存在"看起来可以工作但未经测试"的占位实现（`TODO` 必须标注批次号并列入说明）？
- [ ] 是否有新的 goroutine 没有绑定 `ExecContext.Deadline`？
- [ ] 日志、错误信息中是否可能打印密钥、完整模型上下文或密级为高的数据？
- [ ] 这批代码是否让某个业务域反向依赖了 `internal/platform`？（唯一允许的方向是 platform 依赖业务域）

---

## 8. 与 bald 的边界（防止"借用框架"变成"框架决定架构"）

依据已接受的 ADR-11，仓库采用 bald 作为装配底座，边界如下：

- internal/platform 是唯一允许业务代码 import bald 包的目录：当前只用 `bald/api` 的生命周期接口。经 2026-12-15 A5 P0-CR-09 决议，bald 生成器拥有的 internal/bootstrap 可按需 import 任意 bald 包，用于装配 Provider/能力；必要时可以在 bald 实现所需能力。经 P0-CR-11，bootstrap 允许依赖 internal/platform 的组件装配 API；P0-CR-27 另允许依赖零业务域依赖的 `internal/platform/triggerv1`，用于注册内部 Trigger RPC。此权限仅适用于生成器拥有的 bootstrap 树，不放宽业务域、internal/execctx 或其它包的 bald 依赖边界；internal/bootstrap 仍只能由生成器维护。
- `internal/execctx` 是第二个允许 import bald 的包，且只允许 import `github.com/kalandramo/bald/contextx`。理由见 ADR-12 v2：两条数据访问路径共用同一租户闸门，必须由 execctx 在注入时把身份同步写入 bald contextx 的标准键（`WithTenantID`/`WithUserID`/`WithTraceID`）。任何其它 bald 包，execctx 一律禁止 import，违反视为 F12 升级版，CI dep-check 阻断。
- 注意 bald `contextx` 没有 workspace 键，故 `ExecContext.WorkspaceID` 只存在于 lantai 自身，不镜像给 bald；bald `store` 的隔离只按 tenant 切，与 C4 一致。
- 业务域通过实现 bald 的 `contract.AppProvider` 暴露自己的段（Segments）与构建逻辑（Build），由 `internal/platform` 统一注册进 `appspec.json` 声明的 Component 树。
- `internal/workflow/engine` 的热路径（任务领取、事件追加）**不**经过 bald 的 `store`，直接用 `pgx`+`sqlc`（B1 §0.3 Q2 已建议接受）；只有控制面 CRUD 经 bald `store`。两条路径的租户隔离判断必须调用同一个闸门函数（`internal/execctx` 或桥接层里新增的 `tenantguard.Check`，不得各自实现）。
- 禁止使用 bald 的 `workflow`（argo）包：架构文档 D3 自研解释器与 bald 的 argo 工作流包无关，误用会导致两套"工作流"概念混淆（对应 B1 风险 R11）。

---

## 9. 文档间关系与维护

- 本文档约束**怎么写代码**；架构文档约束**为什么这样设计**；C2 ADR 集约束**具体技术决策的取舍记录**；C4/C5/C6/C7/C8/C9/C10 约束**具体字段级契约**。四者冲突时，优先级：架构文档 > 本文档 > ADR > 具体契约文档的细节字段（细节字段发现问题应修正自身，不得倒逼架构）。
- 本文档的「禁止事项清单」（第 3 节）和「依赖矩阵」（第 4 节）是活文档，每次 P0/P1 新增一个 internal 子域都必须同步更新，走 A5 L2 变更。
- 下一步交付 B2 契约包（C2、C4、C5、C6、C7、C8、C9、C10）会引用本文档的目录路径，确保字段级契约文件直接落在第 1 节规定的位置（如 C5 产出 `schemas/flow.schema.json`，C6 产出 `internal/capability/catalog/` 下的注册表结构）。

---

## 10. 下一步

1. 你确认 B1 §0.3 的三项（Q1、Q2、Q3），本文档第 8 节会据此从"假设 bald"改为"确认 bald"的阻断级约束。
2. 我交付 B2 契约包：C2 ADR 集、C4 DDL、C5 DSL JSON Schema、C6 Capability 契约、C7 插件协议 proto、C8 渠道网关规范、C9 OpenAPI、C10 事件与日志 Schema。
3. B2 冻结后，P0 代码批次按第 6 节「开发顺序」交付，每批对照第 7 节门禁验收。
