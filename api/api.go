// Package api 是 gosvc 的对外入口。
package api

import (
	"fmt"
	"io"

	"gosvc/internal/idem"
	"gosvc/internal/logx"
	"gosvc/internal/mask"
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
	LogSink    io.Writer         // 请求日志落盘处；nil 不打请求日志。落盘前按 mask 包字段集合脱敏
}

// DefaultOptions 返回默认参数。
func DefaultOptions() Options {
	return Options{RatePerSec: 10, IdemTTL: 60, Tokens: map[string]string{"t-demo": "acme"}}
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
	return nil
}

// App 把路由、中间件、幂等表装在一起。
type App struct {
	Router *Router
	Idem   *Store
	Opt    Options
	log    *logx.Logger
}

// New 建应用。
func New(opt Options) (*App, error) {
	if err := opt.validate(); err != nil {
		return nil, err
	}
	a := &App{Router: router.New(), Idem: idem.New(seconds(opt.IdemTTL)), Opt: opt}
	if opt.LogSink != nil {
		a.log = logx.New(opt.LogSink)
	}
	return a, nil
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
	mws := []model.Middleware{mw.Recover(), mw.RequestID()}
	if a.log != nil {
		// 整改点：落盘前按 mask 包的字段集合脱敏；业务处理仍用原值。
		mws = append(mws, a.log.Middleware(mask.Apply))
	}
	mws = append(mws,
		mw.TenantAuth(a.Opt.Tokens),
		mw.RateLimit(a.Opt.RatePerSec),
	)
	chain := mw.Chain(h, mws...)
	chain(c)
	return c.Resp
}

// ServeIdempotent 在 Serve 外面套一层幂等：同键只执行一次。
func (a *App) ServeIdempotent(key string, req *Req) (*Resp, bool) {
	return a.Idem.Do(key, func() *Resp { return a.Serve(req) })
}
