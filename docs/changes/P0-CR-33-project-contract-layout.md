# A5 变更单 P0-CR-33：工程契约目录与文档归属

状态：已接受；目录和归属规则已落地，逐项迁移仍未完成（2026-12-20）。级别：L2。

## 背景

C15 原有目录树只列出 docs/，而仓库已经需要长期规格、验收契约、ADR 和工作记录。若不登记 spec/，顶层目录规则与实际工程契约不一致，开发者无法判断文档应该写入哪里。

## 决议

1. 将 spec/ 登记为工程契约顶层目录，并固定 idea、spec、acceptance、adr、logs 五个职责目录。
2. AGENTS.md 只保留跨任务稳定的归属和边界；具体规格、验收、ADR 和长期工作记录各自落在对应目录。
3. docs/ 继续保存架构、变更、历史事实以及面向用户和贡献者的交付文档；本变更不移动或删除现有 docs 原文。
4. 迁移前先维护 spec/logs/docs-migration-plan.md 的逐文件、逐页面决定。任何物理移动必须在该表记录目标、反向链接和人工复核结果。

## 影响

新建顶层目录规则现在覆盖 spec/；公共文档仓仍由 lantai-docs 维护，assets/source 只是按 SHA 同步的事实缓存。规格与代码行为必须在同一变更中更新，临时运行状态继续放在被忽略的 .dev/。

## 依据

- [`AGENTS.md`](../../AGENTS.md)
- [`docs/c15-repo-guardrails.md`](../c15-repo-guardrails.md)
- [`spec/index.md`](../../spec/index.md)
- [`spec/logs/docs-migration-plan.md`](../../spec/logs/docs-migration-plan.md)
