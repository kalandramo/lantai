# P0-CR-29：升级 Bald v0.83.0

日期：2026-12-17

## 决策

按用户授权，将 Bald 运行时依赖升级到 `v0.83.0`，并按发布依赖表升级 `bconf` 到 `v0.36.1`；随后按用户授权将 AppSpec 生成器升级到 CLI `v0.27.1`，其依赖组合与当前 Bald/bconf 版本一致。

## 实现

- `go.mod` / `go.sum` 固定 Bald 与 bconf 的发布版本。
- 在角色装配中显式声明各进程自有的配置段，以保留严格配置键检查。
- 内部 Workflow Trigger 地址使用 `LANTAI_INTERNAL_WORKFLOW_TRIGGER_ADDR`，归入 Lantai 自有的 `internal` 配置段。Bald 的 bootstrap 契约已占用顶层 `workflow`，因此该配置不放入 `workflow.*`。
- 用进程级崩溃恢复验收暴露出常驻 worker 从 Bald 组件启动钩子的 context 派生运行 context，导致钩子返回后 worker 立即退出。workflow worker、渠道 outbox loop 和飞书适配子进程现从 `context.WithoutCancel` 派生自身生命周期 context，并由组件 `Dispose` 取消。渠道 loop 的完成 channel 捕获为局部值，避免停机时与组件字段清空发生竞态。
- 新增进程集成用例：首个网关在 Workflow Trigger 事务提交后被杀，替代进程回收租约、重放同一 event，并验证只创建一个 Run。失败时输出租户调度和 outbox 状态。

本次只调整框架依赖和进程装配配置边界，不改变 A1 定义的服务职责与工作流后端决策。

## 验收

- `make bald-gen-check`：通过，AppSpec 生成物与声明一致。
- `make test-containers`：通过；PG16 + JetStream 集成测试通过，进程崩溃恢复验证通过，临时容器已清理。
- `make test`：通过（全仓 race），包含 workflow worker 与飞书组件在 Start 钩子 context 结束后的生命周期回归用例。
- `make lint`：通过（0 issues）；`make structure-check`、`make dep-check`、`make tenant-isolation-check` 通过。
- `make capability-lint`：通过（0 错误；保留既有不可逆命令审批警告）。
