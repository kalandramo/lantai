#!/usr/bin/env bash
set -euo pipefail

domains=(
  "workflow/dsl:工作流 DSL 解析与静态检查"
  "workflow/interpreter:工作流纯函数解释器，禁止任何 IO（C15 规则 F1）"
  "workflow/engine:工作流任务领取、租约、调度循环"
  "workflow/store:工作流引擎热路径持久化，pgx+sqlc"
  "workflow/port:Workflow Port 抽象，未来 Temporal 适配点"
  "agent/runtime:Agent 上下文投影、工具三道关、预算扣减"
  "agent/modelrouter:模型路由与计量"
  "agent/eval:评测集与准确率度量"
  "capability/catalog:能力目录、版本、Schema"
  "capability/broker:能力调用的鉴权、幂等、限流、审计"
  "capability/connector:内置连接器实现"
  "channel/gateway:渠道网关内核，去重、验签、标准事件模型"
  "channel/feishu:飞书适配器"
  "controlplane:租户、RBAC、策略、密钥、预算、插件仓库元数据"
  "sandbox/manager:沙箱池、预热、配额、回收"
  "sandbox/gvisor:gVisor 后端"
  "sandbox/egressproxy:出站代理"
  "plugin/protocol:插件进程外协议（由 proto 生成客户端/服务端代码）"
  "plugin/host:Plugin Host Manager"
  "plugin/denorun:Deno/TS 插件宿主"
  "audit:审计事件接收、哈希链、导出"
  "execctx:ExecContext 唯一定义与传播校验"
  "platform:bald 装配粘合层"
)

for entry in "${domains[@]}"; do
  path="internal/${entry%%:*}"
  desc="${entry#*:}"
  mkdir -p "$path"
  doc="$path/doc.go"
  if [ ! -f "$doc" ]; then
    pkg=$(basename "$path")
    cat > "$doc" <<EOF
// Package ${pkg} ${desc}
//
// 依赖边界见 docs/C15 代码仓库分层骨架与实现护栏规范.md §4，
// 机器检查配置见 tools/depcheck/depmatrix.yaml。
package ${pkg}
EOF
    echo "created $doc"
  fi
done

binaries=(
  lantai-api-gateway lantai-channel-gateway lantai-control-plane
  lantai-workflow-engine lantai-agent-runtime lantai-capability-broker
  lantai-plugin-host-manager lantai-sandbox-manager lantai-egress-proxy
  lantai-build-service lantai-audit-service
)
for b in "${binaries[@]}"; do
  mkdir -p "cmd/$b"
  if [ ! -f "cmd/$b/main.go" ]; then
    cat > "cmd/$b/main.go" <<EOF
// $b 只做 appspec 装配与启动，不写业务逻辑（C15 规则 F12）。
package main

func main() {
	// TODO: 接入 internal/platform 的 MustServe（等 ADR-11 bald 决议 Q1 确认后实现）
	panic("not implemented")
}
EOF
    echo "created cmd/$b/main.go"
  fi
done

mkdir -p cmd/harness
if [ ! -f cmd/harness/main.go ]; then
  cat > cmd/harness/main.go <<'EOF'
// harness 是开发模式单进程聚合，只做 import 和 Provider 列表拼装，
// 不写一行业务逻辑（C15 §2）。
package main

func main() {
	panic("not implemented: 等 internal/platform 落地后在此拼装 Provider 列表")
}
EOF
  echo "created cmd/harness/main.go"
fi

mkdir -p pkg/cel sdk/typescript web/console test/chaos test/e2e capabilities
echo "scaffold 完成"