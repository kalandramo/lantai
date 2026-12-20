# Lantai 工程契约索引

本目录保存项目长期契约。它不替代代码、迁移、协议生成物或 `docs/` 中已经存在的架构和变更文档。

## 事实来源

| 内容 | 事实来源 | 归属规则 |
| --- | --- | --- |
| 项目边界与硬规则 | [`AGENTS.md`](../AGENTS.md)、[`docs/c15-repo-guardrails.md`](../docs/c15-repo-guardrails.md) | 规则只能在 AGENTS 或护栏文档中定义 |
| 架构与服务映射 | [`docs/a1-architecture.md`](../docs/a1-architecture.md)、[`docs/b2-upper-contracts.md`](../docs/b2-upper-contracts.md)、[`docs/b2-lower-contracts.md`](../docs/b2-lower-contracts.md) | 规格引用这些文档，不复制其全文 |
| 变更与决策 | [`docs/changes/`](../docs/changes/)、[`docs/decisions-log.md`](../docs/decisions-log.md) | 现有历史记录继续作为兼容事实来源 |
| Go 依赖与质量门禁 | [`go.mod`](../go.mod)、[`Makefile`](../Makefile)、[`.github/workflows/`](../.github/workflows/) | 命令必须能直接执行，CI 不另造一套规则 |
| 服务装配与配置 | [`appspec.json`](../appspec.json)、[`configs/`](../configs/)、[`deploy/`](../deploy/) | AppSpec/Bald 生成物是启动事实来源 |
| 数据库与协议 | [`migrations/`](../migrations/)、[`sqlc.yaml`](../sqlc.yaml)、[`buf.yaml`](../buf.yaml)、[`buf.gen.yaml`](../buf.gen.yaml)、[`proto/`](../proto/) | 迁移和生成配置优先于手写说明 |

## 规格目录

- [`idea/`](idea/)：想法、RFC 和 PRD，不承诺实现。
- [`spec/`](spec/)：已经决定实现的功能规格。
- [`acceptance/`](acceptance/)：可执行的验收契约。
- [`adr/`](adr/)：架构取舍；已有 ADR 等价物先链接到 `docs/changes/`。
- [`logs/`](logs/)：需要长期保留的工作记录。

当前新增决策：[`workflow-backend-receipt-atomicity.md`](adr/workflow-backend-receipt-atomicity.md)。工程契约目录由 [`P0-CR-33-project-contract-layout.md`](../docs/changes/P0-CR-33-project-contract-layout.md) 登记。

## 状态词

- **已实现并验证**：有代码和可复现的测试或人工步骤证据。
- **已决定但未完成**：方向已批准，但验收证据或实现仍缺。
- **计划中**：只有计划或需求记录，没有实现承诺。
- **未验证**：代码可能存在，但当前没有足够证据证明目标环境成立。

## 同步规则

代码仓与公共文档仓分离。代码仓 github.com/kalandramo/lantai 是工程事实来源，公共网站仓
 github.com/kalandramo/lantai-docs 是发布载体。文档仓通过定时任务、手动触发和可选的
repository_dispatch 自动检出代码仓的精确提交，并把 README.md、CHANGELOG.md（存在时）和
docs/**/*.md 同步到文档仓的 assets/source/；data/source-manifest.json 记录提交和 SHA-256 校验值。
文档页面的双语整理仍需人工维护，且不能把缺失的文件、未验证的能力或架构计划写成已实现。

代码行为、迁移、协议和装配文件是各自领域的源；规格与验收文档必须在同一变更中更新。dev 目录
是单次运行状态，已由根 gitignore 忽略。
