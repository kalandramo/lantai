| 日期 | 编号 | 决策 | 决策人 | 影响文档 |
| --- | --- | --- | --- | --- |
| 2026-12-05 | Q1 | 采用 bald 作为服务装配底座（ADR-11） | kalandramo | C15 §8, C2 |
| 2026-12-05 | Q2 | 数据访问分两条路径，共用同一租户闸门（ADR-12） | kalandramo | C2, C4 |
| 2026-12-05 | CR-01 | run_events 主键改为 (run_id, seq, created_at) | kalandramo | C4 §2.2, ADR-15 |
| 2026-12-05 | CR-02 | tasks、node_executions、timers 增加 iteration_key | kalandramo | C4 §2.3-2.5 |
| 2026-12-05 | CR-03 | DSL 禁止隐式顺序流转，非终止节点必须显式 next | kalandramo | C5 §4, E007 |
| 2026-12-05 | CR-04 | ClaimTasks 作为 tenant-isolation 唯一白名单例外 | kalandramo | C4 §2.4, C15 F8 |
| 2026-12-05 | 冲突裁决 | 架构文档 §16.1、§9 与 C15、B2 冲突时，以 C15、B2 为准 | kalandramo | 全部 |
| 2026-12-05 | 5 项不一致 | 见下方步骤 2 | kalandramo | 架构文档, 总览 |
| 待定 | Q3 | 待贴出原文 |  |  |
| 待定 | CR-05, CR-06 | 待批准 |  | C10, 迁移 0003/0004 |