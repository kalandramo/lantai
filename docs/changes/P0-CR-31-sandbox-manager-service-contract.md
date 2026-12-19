# P0-CR-31：sandbox-manager 服务契约补齐

## 冲突

C15 §2 将 sandbox-manager 映射为 cmd/lantai-sandbox-manager，对外协议为内部 gRPC；A1 §5.2、§11.3 还要求租户隔离、预热、配额和回收。当前仓库只有 internal/sandbox/manager、internal/sandbox/gvisor 与池单元/真实 runsc 验收，没有 sandbox-manager 的 proto、RPC 方法、资源请求字段或 appspec.json 角色。

## 影响

直接新增 RPC 会违反 C15 第 13 条和 A5.4/J8 的“不能为将来预留字段、不能凭实现猜协议”约束；直接把 Go Manager 暴露为自定义 HTTP/gRPC 也会把业务规则放进 cmd/，并绕过 bald Provider 装配。

## 当前处理

先交付不依赖外部协议的 internal/platform 生命周期组件：它接收已策略绑定的 manager.Pool 和租户 ExecContext 发现函数，按间隔调用 Pool.Reap，并由 bald 负责启动、取消和停机等待。Manager、gVisor、Pool 与 Deno Host/Worker 的行为证据已独立验收。

## 待裁决

请在下一次 sandbox-manager 契约变更中明确：

1. RPC 方法集（至少 Create/Acquire/Release/Reap 的职责边界，是否允许由 plugin-host-manager 代调）。
2. 请求中的 tenant/workspace/principal/policy/data class 如何从认证的 ExecContext 恢复，哪些字段禁止由调用方直接填写。
3. Acquire 返回的是单次 lease、Plugin Host Unix socket 地址，还是两者的组合；lease 的过期、释放和故障接管语义。
4. appspec 角色、监听地址与 sandbox-manager 到 scanner、egress-proxy、plugin-host-manager 的依赖。

在这些字段获得 A5 接受前，不生成 proto、不接入 cmd/lantai-sandbox-manager，避免冻结错误的线协议。
