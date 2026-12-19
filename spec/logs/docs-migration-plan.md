# 现有文档迁移清单

状态：已决定但未完成。迁移需要人工逐项确认，不能由初始化技能批量搬移。

## 目标

代码仓的 docs 目录继续保存架构、变更和历史事实；spec 目录保存长期规格、验收契约、ADR 和提炼后的工作记录；公共网站仓从代码仓按提交 SHA 自动同步事实材料，再由双语页面人工整理。

## 清单

| 现有材料 | 建议归属 | 当前处理 | 人工确认点 |
| --- | --- | --- | --- |
| docs/a1-architecture.md | docs/reference 与 spec/adr 的链接 | 保留原文 | 确认哪些架构决策需要独立 ADR |
| docs/b1-requirements-pack.md | spec/idea 与 spec/adr 的索引 | 保留原文 | 拆分需求、风险和变更控制时避免丢失上下文 |
| docs/b2-upper-contracts.md、docs/b2-lower-contracts.md | docs/reference | 保留原文 | 确认对外契约是否需要双语页面 |
| docs/c15-repo-guardrails.md、docs/guardrail-pack.md | AGENTS.md 与 docs/reference | 保留原文，AGENTS 提供摘要 | 确认哪些规则要成为可执行检查 |
| docs/changes/*.md | spec/spec、spec/acceptance 或 spec/adr 的链接 | 保留历史记录 | 每份变更单人工判定状态和归属，不能按文件名猜测已实现 |
| docs/decisions-log.md | spec/logs 或 spec/adr | 保留历史记录 | 去重后再迁移，避免把讨论过程当成决策 |
| docs/p0-foundation-stage.md | spec/spec/workflow-foundation.md 与 spec/acceptance/workflow-foundation.md | 已建立对应规格和验收入口 | 核对剩余条目是否有最新证据 |
| docs/quickstart、configuration、operations、reference、release | 公共网站内容 | 已建立网站目录骨架 | 逐页补充真实事实和双语内容，不从架构计划推导实现结论 |

## 操作规则

1. 先建立映射和状态，再移动文件。
2. 一份材料可以保留在 docs 作为历史事实，同时由 spec 文件链接它；删除原文需要明确的人工决定。
3. 公共网站页面不能直接替代源码仓的规格和验收契约。
4. 同步脚本只复制 README.md、CHANGELOG.md（存在时）和 docs/**/*.md，不替代人工内容编辑。
