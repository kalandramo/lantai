# A5 变更单 P0-CR-13：迁移到 bald 根模块

状态：已接受并实施（2026-12-16；用户确认 bald 目录结构已定并授权升级）。
级别：L2。

## 决策依据

bald 的 ADR-0009 `pkg/` 物理迁移已在 2026-12-12 的提交 `7a3c527f` 完成；`v0.82.2` 与 CLI `v0.27.0` 均已打标签。bald 本地工作区仍有未提交优化，本次只依赖已发布标签，不把工作区改动带入 Lantai。

## 决议

- Go 运行时依赖升级到 `github.com/kalandramo/bald v0.82.2`；AppSpec 生成器固定到 CLI `v0.27.0`；`bconf` 固定到 `v0.36.0`。
- 将 appkit 生命周期接口迁移至 `bald/api.Component`，装配入口迁移至 `bald/app`；`mech`、middleware bundle、租户 context 分别使用根模块下的 `bald/mech`、`bald/middleware/bundle`、`bald/contextx`。
- 移除已并入根模块且路径重叠的旧 bald 子模块依赖，避免 Go 报 ambiguous import。
- 保持 Lantai 的 app spec 装配模型、业务域依赖边界、`execctx` 单包白名单及 ADR-12 的数据访问分层。

## 影响与验证

- bald `gen app --adopt` 更新 generator owned 文件；自定义接线和平台组件手动迁移到新公开 API。
- 更新 C15、依赖矩阵、ADR-11/12 与历史版本变更记录。
- 本地缓存的 CLI `v0.27.0` 可执行生成；升级后的 `go mod tidy` 与 `go build ./...` 在离线模式通过。其余项目门禁按 AGENTS.md 执行。
