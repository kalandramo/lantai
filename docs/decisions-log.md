| 日期 | 编号 | 决策 | 决策人 | 影响文档 |
| --- | --- | --- | --- | --- |
| 2026-12-05 | Q1 | 采用 bald 作为服务装配底座（ADR-11 转为已接受） | kalandramo | C15 §8, C2 |
| 2026-12-05 | Q2 | 数据访问分两条路径，共用同一租户闸门（ADR-12 转为已接受） | kalandramo | C2, C4 |
| 2026-12-05 | Q3 | 已于对话开头提供 bald convention overview；细节核对见待办 | kalandramo | D1，待出项目自定义卡 |
| 2026-12-05 | CR-01 | run_events 主键改为 (run_id, seq, created_at) | kalandramo | C4 §2.2, ADR-15 |
| 2026-12-05 | CR-02 | tasks、node_executions、timers 增加 iteration_key | kalandramo | C4 §2.3-2.5 |
| 2026-12-05 | CR-03 | DSL 禁止隐式顺序流转，非终止节点必须显式 next | kalandramo | C5 §4, E007 |
| 2026-12-05 | CR-04 | ClaimTasks 作为 tenant-isolation 唯一白名单例外 | kalandramo | C4 §2.4, C15 F8 |
| 2026-12-05 | CR-05 | 新增 schema ch（inbound_events、identity_bindings） | kalandramo | C10, migrations/0004 |
| 2026-12-05 | CR-06 | 审计链按租户分链，chain_heads 行锁串行化 | kalandramo | C10 §4.2, migrations/0003 |
| 2026-12-05 | 冲突裁决 | 架构文档 §16.1、§9 与 C15、B2 冲突时，以 C15、B2 为准 | kalandramo | 全部 |
| 2026-12-05 | 5 项不一致 | 首批渠道仅飞书；仅 PostgreSQL；§7.2 示例补 next；总览"34 份"改 38 份 | kalandramo | 架构文档, 总览 |
| 2026-12-05 | 项目对外名称 | 使用 lantai（兰台），"太极"作为内部代号不再使用；module path 已是 github.com/kalandramo/lantai | kalandramo | 全部 |