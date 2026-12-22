# P0-CR-31：sandbox-manager 服务契约补齐

状态：L2 变更提案，待架构评审批准。批准前不新增 proto 字段、不接入服务进程。

## 冲突

C15 §2 将 sandbox-manager 映射为 cmd/lantai-sandbox-manager，对外协议为内部 gRPC；A1 §5.2、§11.3 还要求租户隔离、预热、配额和回收。当前仓库只有 internal/sandbox/manager、internal/sandbox/gvisor 与池单元/真实 runsc 验收，没有 sandbox-manager 的 proto、RPC 方法、资源请求字段或 appspec.json 角色。

## 影响

直接新增 RPC 会违反 C15 第 13 条和 A5.4/J8 的“不能为将来预留字段、不能凭实现猜协议”约束；直接把 Go Manager 暴露为自定义 HTTP/gRPC 也会把业务规则放进 cmd/，并绕过 bald Provider 装配。

## 当前处理

先交付不依赖外部协议的 internal/platform 生命周期组件：它接收已策略绑定的 manager.Pool 和租户 ExecContext 发现函数，按间隔调用 Pool.Reap，并由 bald 负责启动、取消和停机等待。Manager、gVisor、Pool 与 Deno Host/Worker 的行为证据已独立验收。P0-CR-31 是阶段4完成进程级接线所需的前置契约；平台 ScanVerifier 与 pool factory 已在当前分支落地，但服务入口仍未启用。

## 建议变更（L2）

建议采用仅供 `plugin-host-manager` 调用的内部 gRPC lease 接口：

1. 方法只定义 `Acquire` 与 `Release`。`Acquire` 是唯一创建/复用入口，并在冷创建和预热命中时都重新验证 active+passed 扫描记录；不暴露独立 `Create`，避免绕开池策略。`Release` 接收由服务签发的 opaque lease ID。租户空闲回收仍是 sandbox-manager 的内部定时动作，不提供跨租户 `Reap` RPC；健康状态使用 gRPC 标准 health service。
2. tenant、workspace、principal、policy version 和 data class 只从短期、请求绑定的内部认证元数据恢复，不进入 protobuf 请求字段。sandbox-manager 对恢复出的 ExecContext 执行完整性校验，安装记录查询仍在逐租户事务和 RLS 下执行。sandbox-manager 与 plugin-host-manager 使用独立的内部 RPC 密钥，避免把服务身份扩大给其它角色。
3. `Acquire` 请求包含当前实现必需的插件摘要、网络策略和资源限制；不接受调用方提供的 `scan_status`。DenyAll 是缺省值，EgressProxyOnly 必须带显式 host allowlist。响应只返回 sandbox opaque ID 与 lease ID；后端访问地址由 plugin-host-manager 的对应 runtime adapter 解析，不在公共协议承诺某个云厂商 endpoint。
4. `Release` 仅接受当前租户签发且尚未消费的 lease ID；跨租户、重复或未知 lease 均拒绝。Lease 以 ExecContext deadline 为最长期限，sandbox-manager 在超时后主动销毁。服务停机时销毁所有已租用实例；启动时在独占的 runsc namespace/bundle root 中清理遗留实例后才报告 READY。该重启清理行为列为必须新增和验证的 gVisor backend 生命周期能力，不能依赖目前尚不存在的 backend reconcile。
5. 在 `appspec.json` 中加入 sandbox-manager gRPC role；Bald `customOptions` 注册 platform service 和 lifecycle component。新服务端口、role config 与内部 RPC key 配置随该 role 一起登记。

该提案仅明确 sandbox-manager 的平台边界，不新增扫描状态写入 API，不让客户端批准扫描结果，也不声称扫描结果来源已签名。真实扫描器/签名信任链和恶意插件红队仍独立标记未验证。

## 影响面与回滚

- 需求：完成 P1 阶段4的服务进程接线出口，调用方限定为 plugin-host-manager。
- 设计：新增并同步 sandbox-manager 服务规格与验收契约；更新 A1 服务清单、C15 映射及本变更单。
- 协议与代码：新增最小 gRPC proto、生成代码、platform server、Bald role/component 装配和认证配置；不更改已发布协议或表结构。
- 测试：覆盖缺失/伪造认证、租户隔离、扫描撤销、默认 DenyAll、lease 单次消费、崩溃重启后清理和 Bald 启停。
- 回滚：移除新增 role、service registration、proto 和对应组件；当前 internal Manager/Pool 与插件安装表不变。因为接口尚未合并上线，不需要在线数据迁移。

请批准或驳回上述服务边界。若批准，按该提案实现并在集成验收后关闭阶段4进程接线出口；若驳回，需要在本变更单给出替代调用方和 lease 语义后再生成协议。

## 待评审边界

该提案由用户授权实现方决定阶段内技术细节后形成。A5 的 L2 架构评审仍需用户确认；确认前不生成 proto、不接入 cmd/lantai-sandbox-manager，避免冻结未接受的线协议。
