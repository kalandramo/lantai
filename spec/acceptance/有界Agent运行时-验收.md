# 有界 Agent 运行时验收

状态：已实现并验证（本地代码门禁与 PG16/JetStream 容器集成通过）；真实模型供应商、生产模型解析器及跨 Agent 持久共享预算仍未验证。

## 验收标准

| ID | 标准 | 验证方式 | 状态 |
|---|---|---|---|
| AR1 | Agent task 使用 Run 固定的、不可变 AgentVersion；跨租户读取被拒绝 | PG16 集成测试创建多租户及多版本记录 | 已实现并验证：Run 固定版本快照、平台 resolver 显式 tenant/workspace 谓词、多租户 PG16 查询测试 |
| AR2 | 模型步骤、token/cost、工具次数和总 deadline 均受硬上限约束 | Runtime fake Provider 单测逐项越界验证 | 已实现并验证：Runtime 边界单测、DSL 活动预算在 task 执行入口再次收紧；跨 Agent 持久共享扣减未实现 |
| AR3 | 未列入 Agent 白名单的能力在 Provider 调用前拒绝；允许工具经同一 Broker 调用 | Broker spy + 生产 Broker PG16 集成测试 | 已实现并验证 Runtime 白名单/Broker spy；Agent task 使用注入式 Executor 端口，生产 Broker 可由平台 Runtime 装配；真实模型→Broker 组合 Provider 未部署 |
| AR4 | Agent 输出 JSON Schema 有效；无效输出按有限次数重试，耗尽后走 DSL `on_failure` | Runtime 单测和 workflow transition 集成测试 | 已实现并验证 Runtime Schema 重试与节点失败事件路径；PG16 Agent 事务测试覆盖成功路径 |
| AR5 | Agent 步骤摘要进入追加式 `agent.step` workflow events；事件不含完整输入、输出或凭证 | PG16 事件读取、字段断言和 RLS 测试 | 已实现并验证：逐步 C10 事件、内容 SHA-256、脱敏字段、PG16 原子提交及解释器回放 |
| AR6 | Agent task 重投复用确定性工具幂等键；完成事件与节点 transition 原子提交 | PG16/JetStream 故障注入集成测试 | 已实现并验证：PG16 注入 agent.step 写入故障，确认任务/Run/event 回滚；租约过期重领后 Broker 稳定键只触发一次 Provider。真实进程崩溃和模型结果恢复未验证 |
| AR7 | 结构、依赖、租户隔离、lint、race test、build、vet 与容器集成通过 | 项目门禁命令，结果记录于阶段变更单 | 已实现并验证：`make structure-check dep-check tenant-isolation-check capability-lint lint vet build test test-containers` |

## 验收步骤

1. 启动仅含测试租户的 PG16、JetStream 环境并运行 Agent workflow 集成用例。
2. 确认正常输入先产生模型步骤，再由 Broker 执行白名单中的测试 Query，最终得到通过 JSON Schema 的输出。
3. 让 fake Provider 请求未授权能力，并分别超过步数、token、费用和 timeout；确认调用被拒绝或停止且未越过 Provider/Broker 边界。
4. 让模型返回无效 JSON，检查有限重试后节点按 DSL `on_failure` 处理。
5. 读取 Run events，核对每个 Agent step 的序号、用量、能力引用、结果类别和内容哈希；确认没有原始提示词、合同正文或凭证。
6. 在模型成功调用工具后、工作流完成事务前注入进程故障并重投任务；确认工具 Provider 最多执行一次、事件链完整且 Run 最终状态与 DSL 一致。

## 验收边界

测试模型 Provider 证明运行时控制语义，不证明真实模型输出质量、供应商可用性、真实价格或数据驻留。阶段 2 不完成用户界面、Agent 发布 UI、模型评测控制台、真实合同 Provider 或生产凭证装配。
