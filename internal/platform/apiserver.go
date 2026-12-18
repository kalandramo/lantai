// Package platform 是 HTTP 面的业务装配钩子（bald gen app 生成一次，
// 此后归你维护——重生成跳过本文件；中间件链是安全策略，归业务自持）。
//
// 域路由经 api.Domain.Routes 挂到本 handler 上（域清单见
// internal/bootstrap/domains.gen.go；域自我接线、路由自持）。
//
// 本函数由 internal/bootstrap/assemble.gen.go 的 api.WithHTTPContract 消费：
// 求值点在契约装载之后、域接线与服务器构造之前，因此入参拿到的是装载后的
// server.http.middleware 段——配置文件里写的限流/超时/CORS/日志跳过路径经
// bundle.FromMiddleware 真的进链，不存在「写了不生效」的中间件段。
package platform

import (
	"net/http"

	"github.com/gin-gonic/gin"

	bootstrapv1 "github.com/kalandramo/bald/bconf/gen/go/bootstrap/v1"
	"github.com/kalandramo/bald/middleware/bundle"
)

// NewRouter 按契约段组织业务 HTTP 路由（gin 引擎 + 横切链）。
//
// 返回的 close 释放桥构造的资源（限流器桶）——框架把它挂成停机 Effect，启动
// 失败与优雅停机两条路径都会回放；err 非 nil 即启动失败（显式配了非法段值，
// 不降级成「没有链」）。
func NewRouter(mw *bootstrapv1.Server_Http_Middleware) (http.Handler, func() error, error) {
	// 契约段 → bundle Option：七段的翻译在桥里做，本函数只决定链的姿态。
	// mw 为 nil（未配置该段）时零 Option，链回到 bundle 的既有默认。
	opts, closeChain, err := bundle.FromMiddleware(mw, circuitBreakerFactories()...)
	if err != nil {
		return nil, nil, err
	}
	router := gin.New()
	// 横切关注点链：bundle 一次构造、HTTP 产出中间件链，链序由框架固化。
	// 业务依赖（Authn/Authz/Audit/Metrics）经 bundle.New 选项注入，
	// 未注入的层自动省略（零开销）。
	//
	// 认证姿态必须显式决定：要么注入 bundle.Authn(...)，要么保留下面的
	// bundle.Public()（= 本服务有意公开、链中无认证层）。两者都不给时
	// bundle.Verify() 报错、出链时告警——「忘了配认证」不该静默变成
	// 一个无认证服务器。契约里没有 authn 段，所以这个姿态只能由业务在这一行
	// 宣布，框架不代替它决定。
	// bundle.Normalized 已裁撤（方案 S 门面收敛）：归一化默认开启、Raw() 显式
	// opt-out——「双传输同源」是缺省正确行为。契约位 bundle.normalized=true
	// 的消费落点即本注释（声明已读，不再产生 Option 行）。
	router.Use(bundle.New(append([]bundle.Option{
		// TODO: 接入认证后删除本行。认证与授权是两个决定，别只改一半：
		//   bundle.Authn(<authenticator>) + bundle.Authz(<authorizer>)
		// 若授权不在本链（域路由组自持 / 只认证不鉴权），用
		//   bundle.AuthnExternal(...) / bundle.AuthzExternal(...) 显式说明位置——
		// 只接 Authn 不表态授权，Bundle.Verify() 会报 AUTHZ_UNDECLARED。
		// 注意：接入认证后仍有端点要公开（登录、验证码、探针）。它们不该靠
		// bundle.Public() 全站放开（那等于关掉认证），而是在路由注册处单独放行。
		bundle.Public(),
	}, opts...)...).Gin()...)
	// TODO: 业务全局中间件（Recovery/RequestID/Logging…）与根路由组。
	return router, closeChain, nil
}

// circuitBreakerFactories is the optional backend extension point for this
// HTTP application. Register one only when its contract enables circuit_breaker.
func circuitBreakerFactories() []bundle.CircuitBreakerFactory { return nil }
