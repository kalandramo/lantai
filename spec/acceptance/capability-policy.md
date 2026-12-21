# Capability 策略验收契约（C13 v1）

状态：已决定但未完成。

## 验收标准

| ID | 标准 | 验证 | 状态 |
| --- | --- | --- | --- |
| CP1 | 只读取 Run 固定的 PolicyVer 对应租户策略；缺失、格式无效或数据库错误均拒绝 | Authorizer 单测；PG16 集成测试覆盖同租户 v1/v2 绑定、跨租户同 ID 隔离；存储故障分支由 fail-closed 错误处理，未单独注入测试 | 部分验证：固定版本、格式和跨租户路径已验证；缺行与数据库故障未注入 |
| CP2 | 没有适用 Allow 时拒绝；任意适用 Deny 覆盖 Allow | CEL Authorizer 单测 | 已实现并验证 |
| CP3 | CEL 只能访问规格声明的只读属性；未知字段、非布尔表达式、编译错误、运行错误、超出成本上限和 Deadline 到期拒绝 | CEL Authorizer 单测 | 部分验证：未知字段、非布尔表达式及已过期 context 有覆盖；成本上限超限仍未单测 |
| CP4 | Agent 白名单与 manifest 约束不能被策略 Allow 扩大 | Broker 单测覆盖白名单与 manifest 拒绝路径 | 未验证 |
| CP5 | manifest 或规则要求审批时，在证据模型实现前拒绝 | Authorizer 单测 | 已实现并验证 |
| CP6 | cp.policies 复合租户键、RLS 隔离和版本不可变性有效 | PG16 集成测试使用非 BYPASSRLS 角色验证跨租户策略隔离、复合键写入、UPDATE/DELETE 被拒绝 | 已实现并验证 |

## 当前证据

P1-CR-35 已批准。Authorizer、策略迁移和上述已标记的验收已实现；workflow-engine 真实 Broker 装配仍未完成。不得据此声明生产策略授权已支持。
