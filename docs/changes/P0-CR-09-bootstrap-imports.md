# A5 变更单 P0-CR-09：bald bootstrap 生成代码依赖

状态：已由用户批准（2026-12-15）；bootstrap 生成树的授权范围扩展为按需接入任意 bald 能力。
级别：L2（仅扩大生成装配层的依赖边，不改变业务运行语义）。

## 原因

已接受的 P0-CR-03 最初仅允许 `internal/bootstrap` 导入 `github.com/kalandramo/bald/pkg/appkit/api` 与 `github.com/kalandramo/bald/pkg/appkit/std`。固定使用的 bald v0.18.1 CLI 为 `appspec.json` 生成可编译服务时，生成装配和自定义接线还直接导入其它 bald 包。用户确认后续还会接入更多 bald 能力，必要时也可以在 bald 实现能力，不限制于本次列出的导入路径。

- `github.com/kalandramo/bald/pkg/appkit`
- `github.com/kalandramo/bald/pkg/middleware/bundle`
- `github.com/kalandramo/bald/bconf/gen/go/bootstrap/v1`
- `github.com/kalandramo/bald/health`

因此此前 `make dep-check` 会拒绝该生成目录。

## 决议

批准 `internal/bootstrap` 生成树按需使用任意 `github.com/kalandramo/bald/` 能力，且需要时可修改 bald 实现并发布/升级依赖。授权仅覆盖 bootstrap 装配边界；业务域、`internal/execctx` 和其它包仍遵守各自依赖约束。depcheck 对 bootstrap 使用 bald 前缀放行，不扩大其他包的权限。

## 影响面

- 代码：`internal/bootstrap/assemble.gen.go` 与 `internal/bootstrap/custom.go` 已由 bald v0.18.1 生成/接线并包含这些导入。
- 架构与依赖门禁：已同步 `docs/c15-repo-guardrails.md` 和 `tools/depcheck/depmatrix.yaml`；`make dep-check`、`make lint` 通过。
- 测试：当前全仓 race 测试、PG16 集成、build、lint 本体和 bald convention 检查已分别运行；dep-check 因此冲突失败。获批后需重新跑完整阶段门禁。
- 兼容性：不改变 appspec、业务域接口或运行语义。

## 回滚方案

撤回白名单和 C15 变更；删除 bald 生成的服务装配切片并恢复 `cmd/lantai-workflow-engine/main.go` 原占位实现，直到选择满足原依赖边界的生成器接入方案。

## 评审记录

2026-12-15：用户批准，确认未来 bald 能力接入与必要的 bald 实现不受本次四条路径清单限制。C15 与 depcheck 已按该授权同步。depcheck 回归测试确认 bootstrap 可用新 bald 子包，而 execctx 的 contextx 限制不变。
