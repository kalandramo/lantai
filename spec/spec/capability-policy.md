# Capability 策略契约（C13 v1）

状态：已决定但未完成。策略边界由 docs/changes/P1-CR-35-capability-policy-contract.md 于 2026-12-21 批准。平台层 Authorizer 和迁移已实现并通过目标单测及 PG16 + JetStream 集成门禁；真实 Broker 其余端口和运行时装配仍未完成。

## 目标与边界

Capability Broker 使用 Run 创建时固定的 `ExecContext.PolicyVer` 做授权。授权结果不能查询或替换成租户当前最新版本。任何无法读取、解析或完整求值的策略均拒绝调用。

v1 的策略集合由 `cp.policies` 的一行表示。`policy_id` 是策略集合 UUID，`version` 是正整数版本；执行上下文编码为规范字符串 `<policy_id UUID>@<version>`。UUID 必须为小写规范形式，版本不允许前导零。策略更新通过新增版本完成。

## 策略文档

```json
{
  "schema_version": 1,
  "rules": [
    {
      "effect": "allow",
      "capability": "crm.contact.read@1",
      "when": "principal.kind == 'user' && capability.data_class_out == 'internal'"
    },
    {
      "effect": "deny",
      "capability": "crm.contact.read@1",
      "when": "principal.id == 'blocked-user'"
    }
  ]
}
```

文档必须拒绝未知字段、空规则、无效引用和不合法 CEL。一个能力引用可以有多条条件规则，它们按下述 Allow/Deny 合并规则共同生效。规则引用必须用 capability-name@positive-version。when 必须是非空 CEL 布尔表达式。

CEL 环境是只读、静态类型化的，仅提供以下字段：

- `tenant.id`、`workspace.id`、`run.id`、`node.id`；
- `principal.id`、`principal.kind`；
- `capability.name`、`capability.version`、`capability.side_effect`、`capability.risk`、`capability.data_class_out`。

未提供的属性（包括资源属性、时间、网络、环境变量和调用参数）不能被表达式引用。所有规则的 CEL 都必须可编译并求值；编译、类型检查、运行时错误或请求 Deadline 到期都按拒绝处理。每份文档最多 256 条规则，每条表达式最多 4096 字节，每条 CEL 求值最多 1000 个操作成本单位。策略不允许调用外部函数、网络或 IO。

## 合并与拒绝规则

只有能力精确引用匹配且 `when` 求值为 true 的规则适用。至少一条适用 Allow 且没有适用 Deny 才能继续；任一适用 Deny 覆盖所有 Allow。没有适用规则时拒绝。

Broker 外层仍需同时满足 Agent 能力白名单和 manifest 限制；策略 Allow 不能扩大任何白名单或 manifest 权限。`manifest.requires_approval` 或适用规则的 `requires_approval: true` 都使本次调用进入审批要求路径。由于当前没有已批准的审批证据模型，v1 在此情形拒绝。

## 存储与隔离

cp.policies 唯一键为 (tenant_id, policy_id, version)。读取必须带 tenant_id、policy_id、version 三个条件，并在事务中设置 lantai.tenant_id 以受 RLS 保护。策略版本只允许 INSERT；数据库拒绝更新和删除。查询缺行、租户不匹配、文档损坏或数据库错误都按拒绝处理。降级到旧的全局 (policy_id, version) 主键时，若跨租户已有重复键，降级迁移明确失败并保留数据。

## 变更边界

扩展 CEL 属性、改变合并顺序、增加外部策略引擎、定义审批证据或改变 `PolicyVer` 格式均需新的 A5 决策，并更新本规格与验收契约。
