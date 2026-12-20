# P1-CR-33：升级 Bald v0.85.1，接入 workflow.engine 严格契约修复

日期：2026-12-20

## 背景

Bald v0.83.0 在严格契约预加载阶段会把 `WORKFLOW_ENGINE_*` 环境变量规范化为
`.workflow.engine`，并在 workflow-engine 进程监听端口前报 `BALD-E200 unknown contract keys`。
Bald 已在 v0.85.1 修复嵌套业务路径白名单和业务叶键下划线保留语义。

## 实现

- 将 `github.com/kalandramo/bald` 升级到 `v0.85.1`。
- 将 `github.com/kalandramo/bald/bconf` 升级到 `v0.36.3`。
- workflow-engine 使用 `StrictContract("workflow.engine")` 声明该业务子树，并用
  `WithUnimplementedSegments("workflow")` 表示该配置由 Lantai 运行时直接消费，不由 Bald Provider 消费。
- 保持其它角色的配置段声明和严格契约检查不变。

## 验收

- `go test ./internal/bootstrap`：通过。
- `make workflow-engine-process-containers`：通过；PG16、NATS JetStream、Temporal 和 Bald
  workflow-engine 真实进程均完成启动、Trigger、重启恢复和清理。

