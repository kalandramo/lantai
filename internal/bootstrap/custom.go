// Package bootstrap 的自定义接线（bald gen app 生成一次，此后归你维护；
// 重生成跳过本文件）。
//
// 生成物 assemble.gen.go 只声明 AppSpec 能表达的东西；第三方 Provider、
// Registrar、拦截器链、探针数据源、Opaque 预算等生成器不认识的接线全部
// 收敛在本文件——装配的声明面仍然只有 Options() 一个入口。
package bootstrap

import (
	"context"
	"google.golang.org/grpc"

	"github.com/kalandramo/bald/api"
	"github.com/kalandramo/bald/app"
	bootstrapv1 "github.com/kalandramo/bald/bconf/gen/go/bootstrap/v1"
	baldlog "github.com/kalandramo/bald/log"
	"github.com/kalandramo/bald/mech"
	"github.com/kalandramo/bald/middleware/bundle"

	"github.com/kalandramo/lantai/internal/platform"
)

// customOptions 返回应用自定义接线，生成物在 Options() 末尾展开它：追加
// 在末尾 = 同名单值字段末者胜，因此可以覆盖生成的面/健康检查/拦截器默认值。
//
// 多角色树里 role 是当前角色名（接线按角色分叉），单角色树为空串。
func customOptions(role string) []app.Option {
	if role == "workflow-engine" {
		// 本角色有 gRPC 面：拦截器链按契约段构造（newGRPCChain）。
		return []app.Option{
			api.WithGRPCOptionsContract(newGRPCChain),
			mech.Components(platform.NewWorkflowRuntimeComponent(platform.WorkflowRuntimeConfig{
				OnCycleFailure: func(err error) {
					baldlog.Error(context.Background(), "workflow worker cycle failed", "error", err)
				},
			})),
		}
	}
	return nil
}

// newGRPCChain 按契约 server.grpc.middleware 段构造 gRPC 服务端选项链（由
// customOptions 的 WithGRPCOptionsContract 在契约装载后求值一次）。
//
// 链序由 bundle 固化（Error 最外层——*berrors.Error 不实现 GRPCStatus()，
// 少了它错误码在 gRPC 边界全丢成 Unknown），rate_limit/timeout 两段的参数
// 来自配置文件。返回的 close 释放桥构造的资源（限流器桶），框架在停机与启动
// 失败两条路径回放它。
func newGRPCChain(mw *bootstrapv1.Server_Grpc_Middleware) ([]grpc.ServerOption, func() error, error) {
	// 契约段 → bundle Option：段的翻译在桥里做，本函数只决定链的姿态。
	// mw 为 nil（未配置该段）时零 Option，链回到 bundle 的既有默认。
	opts, closeChain, err := bundle.FromGRPCMiddleware(mw)
	if err != nil {
		return nil, nil, err
	}
	// 认证姿态与 HTTP 面同理由业务在这一行宣布（契约里没有 authn 段）。
	chain := bundle.New(append([]bundle.Option{
		bundle.Public(), // TODO: 接入认证后删除本行，改为 bundle.Authn(<authenticator>)
	}, opts...)...).GRPCChain()
	// TODO: 业务自有拦截器（Defaulter/Validator…）在这里追加——再给一条
	// grpc.ChainUnaryInterceptor 即可，它在 bundle 链的内侧靠近 handler。
	return chain, closeChain, nil
}
