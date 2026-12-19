# A5 变更单 P0-CR-13：持久化 Run 执行上下文

状态：已接受并实施（2026-12-16，依据用户授权按 A1 总体设计裁量细节）
级别：L2（调整 wf.runs 持久化契约与 Run 启动入口）

## 冲突

- A1 §5.3 要求所有跨服务调用携带完整 ExecContext，缺项即拒绝，其中包含 TraceID、Budget、PolicyVer、DataClass 与 Deadline。
- C15 §5.3 要求 Capability Broker 从同一 ExecContext 校验租户、主体、预算、截止时间与策略。
- B2 上层契约 §2.1 的 wf.runs 仅有 policy_ver 和 principal，缺少 TraceID、Budget、DataClass；wf.runs.context 定义为节点输出索引，不宜暗中兼作安全上下文存储。
- 当前任务执行器只能从 Run 快照恢复主体和策略版本，其余字段会继承 worker 上下文，不能满足 A1 的原始调用身份与审计连续性要求。

## 决议

在 wf.runs 增加可空的 execution_context jsonb 列，存放 Run 启动时确定的 TraceID、初始 BudgetLease、DataClass、Deadline 与 tenant/workspace/principal/RunID/PolicyVer 绑定。该快照不可变；NodeID、Attempt 在每次任务调用时按当前节点派生。任务执行器只允许在该快照完整且与 Run 行一致时调用 Broker。预算实时消耗由 Broker 权威账本维护，不回写初始快照；已发布 FlowVersion 不受影响。

迁移对历史 Run 不伪造安全上下文：旧行保持 NULL，任何需要调用 Broker 的旧 Run fail-closed 并进入可观测的人工恢复路径。Run 创建入口必须在同一事务写入初始上下文；补齐迁移、B2 文档、SQLC 查询和任务执行集成测试后才启用普通 capability worker。当前仓库尚无生产 Run 创建入口，新增的 execctx 快照序列化 API 供该入口使用；生产 Broker 接入仍待完成。

## 影响与回退

- 影响：新增 Run 安全上下文持久化契约；Run 启动方必须提供完整 ExecContext。不增加 proto 字段，除非具体 Run 创建协议已经有明确需要。
- 回退：停止领取 capability 队列；保留列和历史数据，通过向前兼容迁移恢复旧 worker。不得用 worker 身份补齐缺失字段。

## 验收

1. 新 Run 的完整执行上下文与 Run 初始快照同事务写入，后续节点调用只派生节点字段。
2. 缺字段、租户/主体/策略不匹配、过期上下文均在 Broker 调用前拒绝。
3. Budget 在命令成功、失败和 outcome_unknown 路径均无重复扣减，重试沿用同一策略与幂等键。
4. PG16 RLS、事务回滚、worker 重启与跨租户测试覆盖新列。
