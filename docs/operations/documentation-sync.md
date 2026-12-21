# 公共文档同步

状态：已决定但未完成（需要在 GitHub 仓库中启用 Actions，并按需配置通知令牌）。

## 事实来源

- 代码与工程事实来源：github.com/kalandramo/lantai。
- 公共网站仓库：github.com/kalandramo/lantai-docs。
- 文档仓库同步 README.md、CHANGELOG.md（存在时）、docs/**/*.md 和 spec/**/*.md；它不复制源码，也不把架构计划写成已实现功能。

## 自动链路

1. lantai-docs 的 Sync source documentation 工作流每小时检查 lantai 的 main，也支持手动运行和 repository_dispatch。
2. 工作流把源码检出到精确提交，运行 scripts/sync-source.py，将白名单文件复制到 assets/source/。
3. data/source-manifest.json 记录源码仓、分支或标签、提交 SHA、提交时间以及每个文件的 SHA-256。
4. 只有同步内容发生变化时，文档仓才由 github-actions[bot] 提交一次同步提交。

源码仓的 Notify documentation sync 工作流可在 lantai 的 GitHub Secrets 配置
LANTAI_DOCS_SYNC_TOKEN 后，把文档同步从每小时轮询加速为推送后的即时通知。令牌需要能向
kalandramo/lantai-docs 发送 repository_dispatch；未配置时不影响定时同步。

## 内容维护边界

同步目录是机器生成的事实缓存，不直接替代网站的双语编辑页面。网站页面需要引用源码事实时，先检查
data/source-manifest.json 的提交和校验值，再进行人工整理；如果源文件不存在，清单中不会伪造它。

## 开发规格发布

文档站的开发规格入口自动发布 spec/**/*.md，包含 idea/、spec/、acceptance/、adr/ 和 logs/。源文件仍以代码仓为准；文档仓 content/spec/source/ 是生成的中文浏览视图，英文入口明确指向中文原文。每页注明源文件与精确提交，原始副本及 SHA-256 记录在 assets/source/ 和 data/source-manifest.json。

只有已提交并推送的内容才能同步。代码仓 main 上 spec/** 的变更同样触发通知；每小时定时任务作为兜底。未承诺的想法、开发记录和验收计划不等于已经实现或通过验收。
