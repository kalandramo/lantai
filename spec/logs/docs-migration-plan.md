# 文档迁移与归属清单

状态：**已决定但未完成**。本清单已逐项登记；原文保留，拆分与物理迁移尚未执行。

日期：2026-12-20。代码基线：54a9364；网站基线：4ab31dd。

## 授权、范围与事实来源

用户在本轮要求“修复全部，然后做 docs-migration-plan.md”，据此记录逐项保留、链接和纠错决定。该授权覆盖本轮清单与修复；未来删除原文、搬移契约或改变架构方向仍须单项决定。本轮不搬移原文，不复制全文，也不把尚未完成的拆分标成已交付。

| 内容 | 唯一事实来源 | 派生材料 |
| --- | --- | --- |
| 代码行为、版本、配置、SQL/proto 与启动装配 | lantai 源码、go.mod、migrations、生成配置和 AppSpec | 规格、验收与公共页面引用 |
| 架构与硬规则 | docs/a1-architecture.md、B2、C15、AGENTS.md | 规格和公共 reference 摘要 |
| 历史变更与决策 | docs/changes、docs/decisions-log.md | spec/adr 只链接已有决策；新决策单独记录 |
| 长期规格、验收、ADR 和工作记忆 | spec/spec、spec/acceptance、spec/adr、spec/logs | .dev 只保存单次执行状态 |
| 公共用户文档 | lantai-docs/content | 同步缓存不直接替代人工双语页面 |
| 同步事实缓存 | lantai-docs/assets/source、data/source-manifest.json | 只同步 README、存在的 CHANGELOG 和 docs/**/*.md |
| 版本说明、下载和校验值 | 真实 GitHub Release | 当前没有正式 Release，不添加虚构制品 |

## 代码仓 docs 逐文件决定

“保留”表示当前路径继续作为来源；“链接”表示目标只提供入口或摘要。待拆分条目只有完成目标、反向链接与复核后才允许迁移。所有行的本轮决定均来自本轮用户授权；没有逐文件删除授权。状态以各文档正文为准，不由本表推断实现完成。

| 当前文件 | 职责与归属决定 | 目标入口或后续动作 | 执行状态 |
| --- | --- | --- | --- |
| docs/a1-architecture.md | 保留总架构原文 | spec/index.md 与网站 reference/architecture 引用；后续拆 ADR 须独立评审 | 保留已执行 |
| docs/b1-requirements-pack.md | 保留需求与验收门禁 | spec/idea 只链接；已承诺功能另写规格和验收 | 保留已执行，拆分待办 |
| docs/b2-upper-contracts.md | 保留上层契约 | spec/index.md 链接；公共页面按用户主题摘要 | 保留已执行 |
| docs/b2-lower-contracts.md | 保留下层契约 | spec/index.md 链接；细节与源码、迁移交叉核验 | 保留已执行 |
| docs/c15-repo-guardrails.md | 保留分层护栏 | AGENTS 保留摘要；新增 spec 顶层目录按 CR-33 对齐 | 本轮修正 |
| docs/guardrail-pack.md | 保留护栏补充 | 与 C15 逐条去重；冲突走 A5，不能批量合并全文 | 去重待办 |
| docs/changes/P0-CR-09-bootstrap-imports.md | 保留 A5 决策历史 | spec/adr/README.md 链接；实现以 bootstrap 与 depmatrix 为准 | 保留已执行 |
| docs/changes/P0-CR-10-tenant-discovery.md | 保留调度租户例外决策 | C15 与 scheduler 实现引用，公共页面不扩大例外 | 保留已执行 |
| docs/changes/P0-CR-11-bootstrap-platform-provider.md | 保留装配依赖决策 | spec/adr/README.md 链接；生成树不手改 | 保留已执行 |
| docs/changes/P0-CR-12-bald-version-alignment.md | 保留版本对齐历史 | 当前版本只查 go.mod、Makefile 和 CI | 保留已执行 |
| docs/changes/P0-CR-13-bald-root-module-migration.md | 保留模块迁移历史 | 与另一 CR-13 分开；引用时使用完整文件名 | 保留已执行 |
| docs/changes/P0-CR-13-run-execution-context.md | 保留执行上下文决策 | 与另一 CR-13 分开；规格引用完整文件名 | 保留已执行 |
| docs/changes/P0-CR-26-feishu-local-long-connection.md | 保留渠道传输决策 | 本机长连接证据见 p0-foundation-stage；公网 Webhook 独立验收 | 保留已执行 |
| docs/changes/P0-CR-27-channel-trigger-delivery.md | 保留渠道 receipt 原子性契约 | workflow 规格与 receipt ADR 链接；不以文案放宽原子性要求 | 本轮校准边界 |
| docs/changes/P0-CR-28-card-action-token.md | 保留卡片令牌决策与历史 | 后续卡片规格独立链接；不得推断生产发布端已完成 | 保留已执行 |
| docs/changes/P0-CR-29-bald-v0.83-upgrade.md | 保留依赖升级历史 | 当前依赖版本查 go.mod，不把历史版本写成现值 | 保留已执行 |
| docs/changes/P0-CR-30-feishu-file-download.md | 保留文件链路契约 | 区分本机 S3/Vault 验证和生产环境剩余项 | 保留已执行 |
| docs/changes/P0-CR-31-sandbox-manager-service-contract.md | 保留 sandbox 服务决策 | 后续规格与验收独立建立；未完成状态保留 | 保留已执行 |
| docs/changes/P0-CR-32-cubesandbox-lantai-template.md | 保留最终模板事实 | session-extraction 链接；不复制中间模板和凭证 | 保留已执行 |
| docs/changes/P0-CR-33-project-contract-layout.md | 工程契约目录与归属变更单 | 同步 C15、AGENTS 与 spec/index | 本轮新增 |
| docs/changes/P0-G2-workflow-backend.md | 保留后端路线与性能裁决 | spec/adr/README 和 workflow 规格链接；不重写历史数据 | 保留已执行 |
| docs/configuration/README.md | 配置文档入口 | 链接站点 configuration；配置值以源码为准 | 本轮补齐链接 |
| docs/decisions-log.md | 保留决策时间线 | 新 ADR 链接；拆分前区分讨论和已接受决定 | 保留已执行，拆分待办 |
| docs/operations/README.md | 运维文档入口 | 链接站点 operations 与 documentation-sync | 本轮补齐链接 |
| docs/operations/documentation-sync.md | 同步机制说明 | 源通知与站点工作流、manifest 为运行证据 | 本轮更新已核验状态 |
| docs/overview.md | 保留项目概览与历史设计 | 站点首页人工摘要；实现状态查规格与最新验收 | 保留已执行 |
| docs/p0-foundation-stage.md | 保留完整 P0 阶段证据 | workflow 规格只覆盖工作流；sandbox、channel 等继续引用本文件 | 保留已执行 |
| docs/p0-load-report.md | 保留性能报告 | 原始 measurements 文件仍留原位；不提炼成容量承诺 | 保留已执行 |
| docs/quickstart/README.md | 快速上手入口 | 链接站点环境页与根 README | 本轮补齐链接 |
| docs/reference/README.md | 参考资料入口 | 链接站点 reference、架构与护栏原文 | 本轮补齐链接 |
| docs/release/README.md | 发布规则与当前空状态 | 对接真实 Release；无制品时不添加下载链接 | 保留已执行 |

## spec 逐文件决定

| 文件 | 归属与决定 | 执行状态 |
| --- | --- | --- |
| spec/index.md | 长期工程契约入口；补充 CR-33 和 ADR 链接 | 本轮更新 |
| spec/idea/README.md | 未承诺想法与 RFC 的入口 | 保留 |
| spec/spec/workflow-foundation.md | 当前工作流规格；准确区分两后端与未完成门禁 | 本轮修正 |
| spec/acceptance/workflow-foundation.md | 工作流可执行验收；测试命令必须实际覆盖声明 | 本轮修正 |
| spec/adr/README.md | 新旧架构决策链接索引 | 本轮更新 |
| spec/adr/workflow-backend-receipt-atomicity.md | receipt 事务边界与未完成恢复门禁 | 本轮新增；不能放宽 CR-27 |
| spec/logs/README.md | 长期工作记录规则 | 保留 |
| spec/logs/2026-12-20-session-extraction.md | 已核验会话结论；纠正飞书联调状态 | 本轮修正 |
| spec/logs/docs-migration-plan.md | 逐项归属决定、迁移队列与验收标准 | 本轮完成清单，物理迁移未执行 |

## 公共网站逐页面决定

以下路径均相对于 lantai-docs。每个语言文件单独登记；两种语言共享事实来源与决定，但必须分别检查。generated assets/source 不手改；人工页面可以在用户本轮授权下修正版本等事实。

| 页面 | 来源与归属决定 | 本轮动作或后续条件 |
| --- | --- | --- |
| content/_index.en.md | 站点英文首页；README、overview 的人工摘要 | 保留；不把计划当已实现 |
| content/_index.zh-cn.md | 站点中文首页；README、overview 的人工摘要 | 保留；与英文状态一致 |
| content/blog/_index.en.md | 英文博客索引 | 保留；不虚构文章 |
| content/blog/_index.zh-cn.md | 中文博客索引 | 保留；不虚构文章 |
| content/blog/release/_index.en.md | 英文发布文章索引；真实 Release | 保留空状态 |
| content/blog/release/_index.zh-cn.md | 中文发布文章索引；真实 Release | 保留空状态 |
| content/docs/_index.en.md | 英文用户文档入口 | 保留导航 |
| content/docs/_index.zh-cn.md | 中文用户文档入口 | 保留导航 |
| content/docs/configuration/_index.en.md | 英文配置入口 | 保留导航 |
| content/docs/configuration/_index.zh-cn.md | 中文配置入口 | 保留导航 |
| content/docs/configuration/capabilities.en.md | manifest 与能力示例的英文说明 | 保留；示例不等于生产 Broker 已装配 |
| content/docs/configuration/capabilities.zh-cn.md | manifest 与能力示例的中文说明 | 保留；示例不等于生产 Broker 已装配 |
| content/docs/configuration/tooling.en.md | go.mod、Buf、sqlc、migrations 的英文入口 | 本轮纠正 Go 1.27.5 |
| content/docs/configuration/tooling.zh-cn.md | go.mod、Buf、sqlc、migrations 的中文入口 | 本轮纠正 Go 1.27.5 |
| content/docs/configuration/workflows.en.md | DSL 示例与校验器英文说明 | 保留；不外推生产 Temporal 保证 |
| content/docs/configuration/workflows.zh-cn.md | DSL 示例与校验器中文说明 | 保留；不外推生产 Temporal 保证 |
| content/docs/operations/_index.en.md | 英文运维入口 | 保留导航 |
| content/docs/operations/_index.zh-cn.md | 中文运维入口 | 保留导航 |
| content/docs/operations/checks.en.md | Makefile 与 CI 的英文说明 | 保留；命令变更同步核对 |
| content/docs/operations/checks.zh-cn.md | Makefile 与 CI 的中文说明 | 保留；命令变更同步核对 |
| content/docs/operations/database.en.md | migrations、Makefile 的英文说明 | 保留；不声称生产部署已验收 |
| content/docs/operations/database.zh-cn.md | migrations、Makefile 的中文说明 | 保留；不声称生产部署已验收 |
| content/docs/quickstart/_index.en.md | 英文快速上手入口 | 保留导航 |
| content/docs/quickstart/_index.zh-cn.md | 中文快速上手入口 | 保留导航 |
| content/docs/quickstart/environment.en.md | go.mod、Makefile 的英文步骤 | 本轮纠正 Go 1.27.5 |
| content/docs/quickstart/environment.zh-cn.md | go.mod、Makefile 的中文步骤 | 本轮纠正 Go 1.27.5 |
| content/docs/quickstart/repository.en.md | C15、README 的英文目录概览 | 保留人工摘要；新增目录同步补充 |
| content/docs/quickstart/repository.zh-cn.md | C15、README 的中文目录概览 | 保留人工摘要；新增目录同步补充 |
| content/docs/reference/_index.en.md | 英文参考入口 | 保留导航 |
| content/docs/reference/_index.zh-cn.md | 中文参考入口 | 保留导航 |
| content/docs/reference/architecture.en.md | A1、overview 英文摘要 | 保留；实现状态另查规格 |
| content/docs/reference/architecture.zh-cn.md | A1、overview 中文摘要 | 保留；实现状态另查规格 |
| content/docs/reference/guardrails.en.md | AGENTS、C15 英文摘要 | 保留；硬规则以代码仓为准 |
| content/docs/reference/guardrails.zh-cn.md | AGENTS、C15 中文摘要 | 保留；硬规则以代码仓为准 |
| content/downloads/_index.en.md | 英文下载页；真实 Release | 保留无制品状态 |
| content/downloads/_index.zh-cn.md | 中文下载页；真实 Release | 保留无制品状态 |

## 后续迁移队列与完成标准

1. 先处理 guardrail-pack 与 C15 的重复、B1 需求拆分以及 decisions-log 的 ADR 提炼。每份目标只保留单一事实来源，旧路径改链接前必须完成逐项评审。
2. 对 P0 阶段记录按 workflow、channel、sandbox 等域建立规格与验收索引；不能用一份 workflow 规格覆盖全部 P0 范围。
3. 真正移动文件时，在对应行补充目标路径、维护者决定、提交 SHA 和反向链接检查结果；本清单当前没有删除原文的条目。
4. 清单覆盖检查必须满足 docs/**/*.md、spec/**/*.md、网站 content/**/*.md 无漏项、无多余已删除路径。README 作为仓库入口保持原位，原始会话继续由 .gitignore 排除。
5. 公共页面修正后执行 Hugo 构建；源文档提交后用同步脚本更新缓存与 manifest，并核对每个文件的 SHA-256。
6. 本清单的登记工作可以完成，但只有待办拆分和迁移全部验收后才把整体状态改成“已实现并验证”；不能把“保留原文”误报成物理迁移已完成。
