# P0 工作流完整执行负载报告

日期：2026-12-16（Asia/Shanghai）；原始 JSON 的 recorded_at 使用 UTC。

## 完整执行负载

入口为 make workflow-execution-load-containers，程序为 internal/platform/workflow_load_test.go。每次创建独立 PG16 与 NATS JetStream 容器，从空库执行所有现有迁移，结束后删除本次容器，失败时也删除。Go worker 运行于本机 Darwin ARM64，数据库与 NATS 位于 OrbStack Linux ARM64；PG 数据目录使用 tmpfs。这些结果不能直接外推为目标 Linux 生产容量。

每轮通过真实 StartRun 创建 100,000 个 Run：90,000 个等待信号，10,000 个执行 first→second→done，共 20,000 次能力调用。三个租户的权重与到达分布为 4:2:1。使用生产 lifecycle worker、共享加权 scheduler、真实 FlowVersion 数据库 resolver、RLS、任务租约 fencing、解释器和完成事务，以及真实 JetStream durable publisher。Broker 是无外部副作用的确定性测试端口，因此不证明生产 Broker 或连接器性能。

调度延迟从解释器持久化的 task.run_at 计到 worker 领取后派发，包含提交、轮询和积压等待，排除能力执行耗时。时间戳不重置。另报告预定到达时刻到 StartRun 提交的 admission 延迟，避免隐藏入队端积压。

| 场景 | 到达率（Run/s，0 表示突发） | 调度 P95 | 调度 P99 | 平均完成速率 | P95 <200ms |
|---|---:|---:|---:|---:|---|
| 原 worker，固定休眠 | 100 | 1550.072ms | 2755.476ms | 196.1 tasks/s | 未通过 |
| 调整后，受控到达 | 100 | 64.778ms | 123.970ms | 198.0 tasks/s | 通过 |
| 调整后，突发到达（逐语句权重写入） | 0 | 11872.621ms | 12004.252ms | 701.1 tasks/s | 未通过 |
| 批量发送权重更新后，突发到达 | 0 | 9766.913ms | 9927.169ms | 827.9 tasks/s | 未通过 |
| 单语句 CTE 实验（已撤回） | 0 | 10390.444ms | 10580.445ms | 757.9 tasks/s | 未通过 |
| 可选 SQL tracing 诊断轮次 | 0 | 11256.837ms | 11422.298ms | 758.0 tasks/s | 未通过 |

受控到达只提供约 200 tasks/s，不能验证 3000 tasks/s 容量。调整后突发场景完成速率为 701.1 tasks/s，P95 为 11.873s，P0.3 吞吐与该场景延迟均未达标。随后将每轮每租户的独立 UPDATE 改为单事务中的 PostgreSQL pipeline batch，并添加中途写入失败回滚与公平重试测试。100k 突发复测完整性通过，吞吐升至 827.9 tasks/s、P95 降至 9.767s，但仍未达到 3000 tasks/s 和 200ms；门禁按设计返回非零退出码，G2 尚未通过。新旧 worker 都在每个任务领取周期重新争用全局租户选择锁；批量写降低往返次数但无法消除串行租户行锁，这是当前实测瓶颈。原始新增轮次见 workflow-100k-batched-scheduler.json。

原 worker 每轮完成一个任务后仍休眠 100ms。调整后只在空闲或错误时休眠，有工作时立即进行下一次租户选择；每轮仍只执行一个 capability task，不改变共享权重、DSL 分支、租约 fencing 或完成事务边界。受控到达 P95 从 1550.072ms 降至 64.778ms。

全部完整负载确认：10,000 个执行 Run 成功、90,000 个 Run 保持等待、20,000 次能力调用无重复、无剩余任务、120,000 个事件及 120,000 个节点记录、10,000 条 JetStream 成功消息、worker 周期错误为零。调整后的两轮对全部 10,000 个执行 Run 检查事件哈希链和纯函数回放，比较完整回放状态与持久快照一致。原 worker 基线只验证回放终态和序号，未比较完整快照。

## 原始数据与复现

原始数据位于 docs/measurements/p0/：workflow-100k-before.json、workflow-100k-paced.json、workflow-100k-burst.json、workflow-100k-batched-scheduler.json、workflow-100k-atomic-scheduler.json、workflow-100k-query-profile.json、workflow-100k-reserved-scheduler.json、workflow-100k-concurrency128.json、workflow-100k-split-maintenance.json、workflow-100k-optimized-hotpath.json；workflow-smoke.json 是 1,000 Run 小规模用例，不能替代 100k 验收。

默认受控到达：make workflow-execution-load-containers。
突发到达：LANTAI_LOAD_ARRIVAL_RATE=0 make workflow-execution-load-containers。
小规模：LANTAI_LOAD_RUNS=1000 make workflow-execution-load-containers。

LANTAI_LOAD_CONCURRENCY 调整 worker 并发；LANTAI_LOAD_REPORT 指定 JSON 的绝对路径。默认输出使用 build/ 下带到达率和时间戳的文件，避免覆盖前一轮证据。

## 历史 Claim 原语基准

make workflow-load-test 与 test/chaos/workflow_load.sql 只衡量数据库领取查询。在 PG16 Alpine 独立 tmpfs 容器中，三轮均创建并领取 100,000 Run/Task，按每批 1,000 条顺序领取，最后回滚。

| 轮次 | Claim P50 | Claim P95 | 最大批耗时 | 领取吞吐估算 |
|---|---:|---:|---:|---:|
| 1 | 25.234ms | 36.516ms | 37.511ms | 39,866.9 tasks/s |
| 2 | 24.636ms | 36.185ms | 40.141ms | 40,052.1 tasks/s |
| 3 | 24.440ms | 34.505ms | 35.878ms | 41,212.1 tasks/s |
| 中位数 | 24.636ms | 36.185ms | 37.511ms | 40,052.1 tasks/s |

诊断轮次的可选 QueryTracer 显示 cp.tenants 候选锁是显著竞争点；但 tracing 增加了测量开销。该轮原始数据保留在 workflow-100k-query-profile.json，仅作定位线索，正式结论以未启用 tracing 的多轮测试为准。

Claim 原语基准不含共享租户调度、解释器、FlowVersion 解析、完成事务或 JetStream，不能作为真实执行吞吐与 NFR-PERF-02 的证据。

## 本机资源诊断（2026-12-19）

3000 tasks/s 与调度 P95 <200ms 的项目门槛没有指定参考硬件型号或资源配额，因此不能据此判定某台机器“硬件达标”。为回答本机资源是否可能限制结果，在相同 100k 突发负载（90k waiting、10k executable、20k capability task）下，以 concurrency=64、task batch=100、scheduler reservation=1024 连跑三轮，并采集宿主机 CPU 与 PG/NATS 容器资源。

本机为 Apple M4、10 个逻辑 CPU、16 GiB RAM；Go worker 运行于 macOS ARM64，PostgreSQL 16.16 与 JetStream 运行于 OrbStack ARM64 Linux VM。OrbStack VM 暴露 10 CPU、7.8 GiB RAM。三轮吞吐为 1,397.5、1,538.0、1,560.1 tasks/s；调度 P95 为 308ms、1,917ms、652ms；正确性均通过，性能门槛均未通过。宿主机 CPU 忙碌率采样中位数为 88.05%、峰值 96.52%，PostgreSQL 容器峰值约 363% CPU、1.53 GiB 内存。压测间隙的宿主 CPU 忙碌率中位数约 26.44%，说明主机还存在背景负载。

这组诊断说明当前本机运行环境接近 CPU 上限，吞吐和 P95 会受主机负载影响；采样只有三轮且延迟波动明显，所以不作为稳定容量结论，也不能将差距单独归因于硬件或代码。Go worker 在宿主机、数据库和 JetStream 在虚拟机的拓扑也不等同于目标 Linux 部署。目标环境规格确定后，需按相同数据量、语义和并发参数复测，并另采集 CPU、内存、磁盘和数据库等待指标。结构化原始数据见 [workflow-hardware-assessment.json](measurements/p0/workflow-hardware-assessment.json)。

## 2026-12-19 固定配置突发复测

退出常驻兰台 PostgreSQL 容器后，使用一次性 PG16 + JetStream 容器重新测量三轮。配置为 LANTAI_LOAD_ARRIVAL_RATE=0、LANTAI_LOAD_CONCURRENCY=64、LANTAI_LOAD_TASK_BATCH=100、LANTAI_LOAD_SCHEDULER_RESERVATION=1024。每轮仍创建 100,000 个 Run，其中 90,000 个等待信号、10,000 个执行双能力节点。

| 轮次 | 吞吐 | 调度 P95 | Admission P95 | 正确性 | Worker 错误 |
|---|---:|---:|---:|---|---:|
| 1 | 1,415.2 tasks/s | 757.544ms | 7,615.302ms | 通过 | 0 |
| 2 | 1,661.4 tasks/s | 439.304ms | 8,315.962ms | 通过 | 0 |
| 3 | 1,644.5 tasks/s | 370.185ms | 8,404.134ms | 通过 | 0 |
| 中位数 | **1,644.5 tasks/s** | **439.304ms** | **8,315.962ms** | **通过** | **0** |

三轮的 10,000 个执行 Run 均成功完成，回放一致性通过，临时容器在每轮结束后删除。吞吐门槛 3,000 tasks/s 与调度 P95 200ms 均未达到。本轮固定配置原始数据见 [workflow-100k-burst-20261219.json](measurements/p0/workflow-100k-burst-20261219.json)。


## 调度器迭代记录（2026-12-16）

| 轮次 | 变化 | Worker | 吞吐 | P95 | 判定 |
|---|---|---:|---:|---:|---|
| 批量调度更新 | scheduler 权重写批量发送 | 32 | 827.9 tasks/s | 9.767s | 未达标 |
| 全局 CTE 实验 | 一条 SQL 完成选择与更新；因性能更差已撤回 | 32 | 757.9 tasks/s | 10.390s | 未达标 |
| 逐轮租户预留 | 每轮共享选择事务预留 32 次平滑加权序列 | 32 | 947.5 tasks/s | 6.670s | 未达标 |
| 增加连接/Worker | 128 Worker；首次受 PG max_connections=100 限制，容器提高到 300 后完成 | 128 | 743.5 tasks/s | 9.149s | 未达标 |
| 分离维护循环 | timer/signal/outbox 空扫描不再占 capability 热循环 | 32 | 1036.7 tasks/s | 4.972s | 未达标 |
| 合并 Run 读取与租约续期 | 同一 tenant 事务内读取并续期 | 32 | 1061.3 tasks/s | 4.120s | 未达标 |
| 预留 256 次租户轮转，受控到达 | 每个数据库预留批次发 256 个租户 turn | 32 | 198.0 tasks/s* | 81.651ms | latency 通过；容量未施压 |
| 预留 256 次租户轮转，突发到达 | 同一配置，100k Run/20k task | 32 | 1169.1 tasks/s | 3.957s | 未达标 |
| 预留 1024 次租户轮转，突发到达 | 同一配置，100k Run/20k task | 32 | 1220.3 tasks/s | 3.585s | 未达标 |

各轮 correctness_passed 均为 true，最终所有 Run 状态、事件、节点记录、消息和回放检查一致。最近几轮使用不同临时容器和少量并发任务，吞吐差异可能有环境噪声；只有一轮/配置不能证明性能门槛。正式 P0 性能验收仍失败；后续应在固定配置重复测量，并按实测热点逐项优化。128 Worker 的配置不是推荐值，数据库连接上限不足时应在启动配置阶段拒绝或限制 worker 并发。

* 256 reservation 的受控到达只注入 100 Run/s，实际约 198 tasks/s，因此 81.651ms 只证明该到达率下的调度延迟。突发轮 correctness_passed=true，但 P95 与吞吐仍不达标。256 两轮和 1024 突发轮的原始 JSON 分别为 workflow-100k-reservation256-paced.json、workflow-100k-reservation256-burst.json、workflow-100k-reservation1024-burst.json。把批次从 256 增至 1024 仅小幅提高吞吐，仍只有目标的 40.7%，说明单纯降低租户选择锁频次不足以过门槛。负载程序以 LANTAI_LOAD_SCHEDULER_RESERVATION 指定 reservation 数并将实际值写入 JSON；缺省值由 worker 按 min(32, concurrency) 选择。
