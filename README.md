# Lantai

Lantai 是一个 Go monorepo 形式的企业智能体平台。服务通过 `appspec.json` 和 Bald Provider 装配；工作流、渠道、能力、插件、沙箱和审计代码位于 `internal/`，TypeScript SDK 位于 `sdk/typescript/`。

项目契约从 [`spec/index.md`](spec/index.md) 开始。架构、需求和历史变更仍以 [`docs/`](docs/) 中的现有文档为事实来源；`spec/` 只负责长期规格、验收契约和归属索引。

## 开发

需要 Go 1.27.5（版本见 `go.mod`）。基础检查和测试：

```bash
make build
make structure-check
make dep-check
make tenant-isolation-check
make capability-lint
make vet
make lint
make test
```

需要 PostgreSQL 16 和 NATS JetStream 的事务、租约和故障验收：

```bash
make test-containers
```

`make test-integration` 使用外部提供的 `LANTAI_TEST_DB_DSN` 和 `LANTAI_TEST_NATS_URL`。Deno/TypeScript 契约使用 `make test-deno`；协议和 SQL 生成使用 `make gen`。

## 当前边界

PostgreSQL Worker 与 Temporal Worker 可以在 mixed 模式同时运行，Run 的执行后端绑定持久化在 `wf.run_backends`，后续控制操作按绑定路由。该能力的规格和验收入口见 [`spec/spec/workflow-foundation.md`](spec/spec/workflow-foundation.md) 与 [`spec/acceptance/workflow-foundation.md`](spec/acceptance/workflow-foundation.md)。

真实飞书私聊长连接到 Go ingress、receipt、outbox 和本地无副作用 Flow/Trigger Run 已完成验证；生产 Capability Broker 装配、生产 S3/Vault、生产 Flow/Trigger 与卡片动作令牌注入，以及 Webhook 公网验证仍未完成或未验证。
