// Package api 是 gosvc 的对外入口。
package api

import (
	"fmt"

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
	RatePerSec     int               // 每租户每秒许可请求数，默认 10
	IdemTTL        int               // 幂等“有结果”键存活秒数，默认 60
	IdemPendingTTL int               // 幂等“占位”超时秒数，默认 2；超时占位视为认领者卡死并允许重领
	Tokens         map[string]string // token -> tenant
}

// DefaultOptions 返回默认参数。
func DefaultOptions() Options {
	return Options{RatePerSec: 10, IdemTTL: 60, IdemPendingTTL: 2, Tokens: map[string]string{"t-demo": "acme"}}
}

func (o Options) validate() error {
	if o.RatePerSec <= 0 || o.RatePerSec > 10000 {
		return fmt.Errorf("%w: RatePerSec=%d", model.ErrBadRequest, o.RatePerSec)
	}
	if o.IdemTTL <= 0 {
		return fmt.Errorf("%w: IdemTTL=%d", model.ErrBadRequest, o.IdemTTL)
	}
	if o.IdemPendingTTL <= 0 {
		return fmt.Errorf("%w: IdemPendingTTL=%d", model.ErrBadRequest, o.IdemPendingTTL)
	}
	if len(o.Tokens) == 0 {
		return fmt.Errorf("%w: Tokens 为空", model.ErrBadRequest)
	}
	return nil
}

// App 把路由、中间件、幂等表装在一起。
type App struct {
	Router *Router
	Idem   *Store
	Opt    Options
}

// New 建应用。
func New(opt Options) (*App, error) {
	if err := opt.validate(); err != nil {
		return nil, err
	}
	return &App{
		Router: router.New(),
		Idem: idem.NewConfig(idem.Config{
			ResultTTL:  seconds(opt.IdemTTL),
			PendingTTL: seconds(opt.IdemPendingTTL),
		}),
		Opt: opt,
	}, nil
}

// Serve 跑一次请求：匹配路由、过中间件链、写回响应。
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
