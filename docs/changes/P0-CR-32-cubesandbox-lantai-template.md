# P0-CR-32：Lantai CubeSandbox 运行时模板

## 结论

创建一个 Lantai 专用的 CubeSandbox **运行时模板**。模板只提供受限的 Deno/Plugin Host 运行环境，不内置租户数据、插件代码、Cube API 凭证或工作流状态。

认证按当前决策保持可选：裸调用可以启动；如果后续配置 API key，客户端从平台配置读取并交给 CubeSandbox SDK，不能进入 ExecContext、插件输入或日志。

## 模板内容

- CubeSandbox 官方 `sandbox-code` 运行时底座（包含 `envd` 0.5.11）和 Deno 2.9.3。
- 仓库 `sdk/typescript` 的 Host、Worker、协议生成物和锁定依赖。
- Lantai Host 启动包装器，负责启动 envd、等待插件包和租户文件、启动 Host、报告 readiness 和接收停止信号。
- 25051 TCP 入口：HTTP `/health` 由桥接层直接回答，其它流量转发到 Host Unix socket；49983 保留给 Cube envd。25051 落在数据节点放通的 20000-29999 端口范围内。
- 默认无出站网络；Worker 继续保持 `net/env/run/ffi/sys/import` 禁止。
- 受限临时目录和明确的 CPU、内存、磁盘、进程及输出上限。
- 健康检查只报告 Host 是否 ready，不暴露租户或插件内容。

## 不放入模板的内容

- 租户 ID、workspace、Principal、策略版本和预算余额。租户 ID 运行时写入 `/workspace/.lantai/tenant_id`；本地直接启动时可用 `LANTAI_TENANT_ID` 覆盖。
- 插件源码或未验证的插件包。
- CubeSandbox API key、Vault token、飞书凭证和其它平台密钥。
- 任何工作流状态、数据库连接或出站代理凭证。

## 接入边界

现有 `sdk/typescript/host/main.ts` 只绑定 Unix socket。模板用受控的 TCP 复用桥接层提供远程入口，健康探针不会依赖插件已上传。后续适配必须明确以下两个动作：

1. Lantai 创建 sandbox 后，把已通过扫描的插件包写入 `/workspace/plugin.ts`，把租户 ID 写入 `/workspace/.lantai/tenant_id`，再以可信 ExecContext 调用 Host。Cube 的 `envVars` 只注入 envd 启动的子进程，不会注入模板 PID 1，因此不能作为 Host 启动条件。
2. Lantai 通过实例级访问令牌调用 Host；Host 仍检查请求中的 tenant 与 target，CubeSandbox 的控制面 token 不得替代 Lantai 的租户授权。

这两个动作的契约已在本次远程闭环中验证；本变更仍不新增 sandbox-manager proto 或 cmd 服务协议。

## 已完成验收

已用匿名 Cube API 创建并验证最终模板 `tpl-9e3a91e4243e411cadf96e8f`（别名 `lantai-plugin-host-v0-1-11`），镜像为 `msc-prd-ci-harbor.was.ink/wechatopenai/lantai-plugin-host:v0.1.11@sha256:3338d2ebae2c4a19a597ff03e91935b5716933b4960c5c8e29495e69a14779fa`。模板状态为 `READY`，配置 1 CPU、512 MiB、1 GiB 可写层、`allowInternetAccess=false`，暴露 49983/25051，25051 HTTP probe 通过。

最终实例 `c253fe7e2d66467196fe2c8cbd013a8d` 验证了完整远程闭环：通过实例级 token 向 49983 写入租户文件 `/workspace/.lantai/tenant_id` 和已扫描插件 `/workspace/plugin.ts`；25051 `/health` 返回正常；直接宿主端口和 CubeProxy gRPC 入口 `10.82.138.249:31412` 的 `Health` 与 `Invoke` 均成功，`Invoke` 返回插件回显 echoed.hello=cube。验证实例已销毁。租户压力、出站代理和生产模板发布仍是后续验收项。
