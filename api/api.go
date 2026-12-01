// Package api 是 gosvc 的对外入口。
package api

import (
	"fmt"
	"time"

	"gosvc/internal/health"
	"gosvc/internal/idem"
	"gosvc/internal/model"
	"gosvc/internal/mw"
	"gosvc/internal/router"
)

// 类型别名，调用方不必直接依赖 internal。
type (
	Ctx        = model.Ctx
	Req        = model.Req
	Resp       = model.Resp
	Handler    = model.Handler
	Middleware = model.Middleware
	Router     = router.Router
	Store      = idem.Store
)

// Options 是所有可调参数的唯一入口。
type Options struct {
	RatePerSec int               // 每租户每秒许可请求数，默认 10
	IdemTTL    int               // 幂等键存活秒数，默认 60
	Tokens     map[string]string // token -> tenant

	ReadyTimeoutMS int                     // 就绪探针依赖检查超时（毫秒），默认 2000
	ReadyChecks    map[string]health.Check // 就绪探针依赖检查；为空时用一个恒 ok 的 db 占位
}

// DefaultOptions 返回默认参数。
func DefaultOptions() Options {
	return Options{
		RatePerSec:     10,
		IdemTTL:        60,
		Tokens:         map[string]string{"t-demo": "acme"},
		ReadyTimeoutMS: 2000,
		ReadyChecks: map[string]health.Check{
			"db": func() error { return nil },
		},
	}
}

func (o Options) validate() error {
	if o.RatePerSec <= 0 || o.RatePerSec > 10000 {
		return fmt.Errorf("%w: RatePerSec=%d", model.ErrBadRequest, o.RatePerSec)
	}
	if o.IdemTTL <= 0 {
		return fmt.Errorf("%w: IdemTTL=%d", model.ErrBadRequest, o.IdemTTL)
	}
	if len(o.Tokens) == 0 {
		return fmt.Errorf("%w: Tokens 为空", model.ErrBadRequest)
	}
	if o.ReadyTimeoutMS < 0 || o.ReadyTimeoutMS > 60000 {
		return fmt.Errorf("%w: ReadyTimeoutMS=%d 应在 [0,60000]", model.ErrBadRequest, o.ReadyTimeoutMS)
	}
	return nil
}

// App 把路由、中间件、幂等表装在一起。
type App struct {
	Router       *Router
	Idem         *Store
	Opt          Options
	ReadyTimeout time.Duration
	ReadyChecks  map[string]health.Check
}

// New 建应用。
func New(opt Options) (*App, error) {
	if err := opt.validate(); err != nil {
		return nil, err
	}
	timeout := time.Duration(opt.ReadyTimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	checks := opt.ReadyChecks
	if len(checks) == 0 {
		checks = map[string]health.Check{"db": func() error { return nil }}
	}
	a := &App{
		Router:       router.New(),
		Idem:         idem.New(seconds(opt.IdemTTL)),
		Opt:          opt,
		ReadyTimeout: timeout,
		ReadyChecks:  checks,
	}
	// 存活与就绪探针在路由表中注册；Serve 对探针路径跳过租户鉴权/限流链。
	a.Router.Add("GET", "/livez", LiveHandler())
	a.Router.Add("GET", "/readyz", ReadyHandler(checks, timeout))
	return a, nil
}

// Serve 跑一次请求：匹配路由、过中间件链、写回响应。
// /livez 与 /readyz 是基础设施探针，直接执行处理器，不经过鉴权与限流
// （探针没有租户令牌，也不应占用租户令牌桶）。
func (a *App) Serve(req *Req) *Resp {
	h, vars, ok := a.Router.Match(req.Method, req.Path)
	if !ok {
		return &Resp{Code: 404, Body: []byte("no route")}
	}
	for k, v := range vars {
		if req.Vars == nil {
			req.Vars = map[string]string{}
		}
		req.Vars[k] = v
	}
	c := model.NewCtx(req)
	if IsProbePath(req.Method, req.Path) {
		h(c)
		return c.Resp
	}
	chain := mw.Chain(h,
		mw.Recover(),
		mw.RequestID(),
		mw.TenantAuth(a.Opt.Tokens),
		mw.RateLimit(a.Opt.RatePerSec),
	)
	chain(c)
	return c.Resp
}

// ServeIdempotent 在 Serve 外面套一层幂等：同键只执行一次。
func (a *App) ServeIdempotent(key string, req *Req) (*Resp, bool) {
	return a.Idem.Do(key, func() *Resp { return a.Serve(req) })
}
