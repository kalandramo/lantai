# A5 变更单 P0-CR-11：bootstrap 装配 platform 组件

状态：已接受（2026-12-15；用户授权按 A1 总体设计完善实现细节）。
级别：L2。

## 冲突

A1/C15 要求 platform 拥有组件装配与跨域生命周期协调；worker 运行时必须进入 bald AppSpec 管理的 Start/Dispose 生命周期。现有 depmatrix 禁止生成的 internal/bootstrap 引用 internal/platform，导致 worker 组件无法进入服务装配树。

## 决议

只允许 internal/bootstrap 依赖 internal/platform 的装配 API。bootstrap 只创建并注册组件，不承载业务规则；internal/platform 不反向依赖 bootstrap。业务域依赖矩阵保持不变，bootstrap 的任意 bald import 权限仍按 P0-CR-09 限定。

## 影响与验证

- 更新 C15、机器依赖矩阵和 dep-check。
- workflow-engine 由 bootstrap 注册 platform-owned WorkflowRuntimeComponent；bald 管理其启动和停机。
- 回退时移除组件注册与 bootstrap → platform 依赖，不影响 engine 的逐租户事务原语。
