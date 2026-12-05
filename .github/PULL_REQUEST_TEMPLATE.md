这批改了什么 / 属于 C15 第 6 节哪个批次

自检（提交前本地跑过，而不是等 CI）
[] make structure-check
[] make dep-check
[] make tenant-isolation-check（如改了 SQL）
• make capability-lint（如新增/改了 Capability manifest）
• make lint && make test

人工评审清单（C15 §7.3，评审者逐条打勾，不是提交者自证）
• 新文件都落在 C15 §1 允许的目录
• 新增跨包调用都在依赖矩阵登记（tools/depcheck/depmatrix.yaml 有无需要同步的改动）
• 有副作用的 Capability 都声明了幂等键与补偿（或显式标注不可逆并要求审批）
• 没有"看起来能跑但没测试"的占位实现；遗留 TODO 标了批次号
• 新 goroutine 都绑定了 ExecContext.Deadline
• 日志/错误信息不会打印密钥、完整模型上下文或高密级数据
• 没有业务域反向依赖 internal/platform

如果这批代码和设计文档冲突
写清楚冲突点和你的处理方式，不要自行"合理化"后默默改掉文档没说的部分。