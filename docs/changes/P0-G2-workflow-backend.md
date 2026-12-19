# A5 P0-G2：工作流后端路线裁决

日期：2026-12-16。范围：A1 D4/D5、G2；依据 B1 R2/R10 与 P0.5 实测。

## 触发条件

A1 §7.8 约定：自研 PostgreSQL 解释器若未达到 10 万 Run 目标，改用 Temporal 作为执行后端，DSL 与设计器保持不变。overview G2 同样要求引擎崩溃注入全通过且 10 万 Run 达标，失败后更新 ADR。

100k 完整执行负载创建 100,000 Run，其中 90,000 等待信号、10,000 执行双能力节点，共 20,000 capability task；权重 4:2:1；RLS、任务租约、FlowVersion resolver、解释器事务、JetStream durable publisher 和全量回放校验均参与。全部负载轮 correctness_passed=true，未重复调用且回放快照一致，但性能断言失败。

| 配置 | 完成速率 | 调度 P95 | 结论 |
|---|---:|---:|---|
| Worker concurrency 32，scheduler reservation 256 | 1,169.1 tasks/s | 3.957s | 低于 3,000 tasks/s 和 200ms |
| Worker concurrency 32，scheduler reservation 1,024 | 1,220.3 tasks/s | 3.585s | 仅为吞吐目标 40.7%，延迟仍是目标 17.9 倍 |

更大 reservation 只把租户选择锁频率降低，却未解决完整事务热路径开销；本轮停止继续调大预留批次。测试主机为 macOS ARM64，PG16/NATS 在 OrbStack ARM64；需要在目标 Linux 环境复测前不应把数值视为生产容量承诺，但当前目标与同机实测差距足以触发架构后备路线。

## 决议

1. D4（PostgreSQL 自研工作流调度/租约/计时后端）在 G2 性能验收中判失败，不作为后续默认执行后端。
2. 按 A1 §7.8 选择 Temporal 作为持久化执行与调度后端；保持 Lantai DSL、纯函数 Interpreter、FlowVersion 发布语义、Capability Broker 和 tenant ExecContext 为产品契约。Temporal Worker 只能通过 Broker 调用能力；不可在 Workflow 中做外部 I/O。
3. D5 Workflow Port 从“未来替换点”提升为强制边界：API、Channel、Agent 只依赖 port；Temporal 是首个生产 adapter。现有 PG engine 保留为已验收原型和负载基线，不能和 Temporal 同时领取同一 Run。
4. Temporal 的 PostgreSQL persistence/schema、namespace/tenant 隔离、HA、备份恢复、升级兼容和私有化运维成本列入 P1 设计门禁；未完成前不做生产部署。应用层 Run 查询与审计投影由 Temporal adapter 通过事务性 Activities 更新，需确保单一权威状态来源。
5. 本决议不宣称 G2 全部通过：gVisor cgroup 实际资源限制、沙箱预热/冷启动、Egress Proxy 完整阻断矩阵仍未验收；G2 状态为“PG 后端路线失败，Temporal 路线已选，沙箱证据待补”。

## 落地顺序

P1-A：定义 Workflow Port 的 Start/Signal/Cancel/Query 和版本化 DSL 输入；P1-B：Temporal adapter、活动幂等与 Run projection；P1-C：同一 100k 负载和进程崩溃矩阵对比；P1-D：部署与备份演练。切换前不删除现有 PG 表、迁移或 engine 原型。

## 对照门禁

| 条目 | 状态 | 证据 |
|---|---|---|
| 工作流完整执行正确性 | 通过 | docs/p0-load-report.md 与 docs/measurements/p0/workflow-100k-reservation1024-burst.json |
| 3,000 tasks/s | 失败 | 1,220.3 tasks/s |
| 调度 P95 < 200ms | 失败 | 3.585s |
| P0 沙箱 G2 | 未完成 | docs/p0-foundation-stage.md 当前快照 |
