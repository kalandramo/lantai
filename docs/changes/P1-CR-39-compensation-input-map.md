# P1-CR-39：定义 Capability 补偿输入映射

状态：已实现并验证（mapper 规则和生产 Broker 集成调用已验证）；现有已发布 manifest v2 不变。后续需要新版本 manifest 和真实 Provider 输出字段，才能验收业务补偿。

## 决策

compensate.input_map 的每个键对应补偿 Capability 输入字段；值为 RFC 6901 JSON Pointer 字符串，路径相对于原成功 broker.Result.Output。空指针引用完整结果。只允许读取 JSON 中存在的字段和数组下标，不支持表达式、动态模板、原请求输入、网络或数据库查询。最终映射结果仍须通过目标 manifest 的输入 Schema。

选 JSON Pointer 是因为补偿接口当前只持有原成功结果，不持有原始 Provider 输入；读路径具备静态、确定、无 IO 的语义，可在调用补偿 Provider 前完成 Schema 校验。放弃任意 CEL 或模板表达式，避免扩大执行能力、引入运行时依赖和不可预测的访问边界。

## 验证边界

平台 mapper 单测覆盖转义字段名、数组索引、非法 escape、缺失成员和标量路径穿越；PG16 生产 Broker 集成测试通过原 Provider 结果映射并调用补偿 Provider。真实合同 Provider 的前态结果字段以及已发布 Capability 新版本在阶段 3 验收。
