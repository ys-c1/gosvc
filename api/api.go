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
	RatePerSec int           // 每租户每秒许可请求数，默认 10
	IdemTTL    int           // 幂等键存活秒数，默认 60
	DrainCap   time.Duration // 停机排空硬上限，默认 60s；覆盖请求+后台任务
	Tokens     map[string]string // token -> tenant
}

// 排空硬上限的合法窗口：短于 5s 会砍掉在跑任务，长于 10min 会拖垮发布窗口。
const (
	minDrainCap = 5 * time.Second
	maxDrainCap = 10 * time.Minute
)

// DefaultOptions 返回默认参数。
func DefaultOptions() Options {
	return Options{
		RatePerSec: 10,
		IdemTTL:    60,
		DrainCap:   DefaultDrainCap,
		Tokens:     map[string]string{"t-demo": "acme"},
	}
}

// DefaultDrainCap 是排空硬上限默认值，取值依据见 docs/drain-cap.md。
const DefaultDrainCap = 60 * time.Second

func (o Options) validate() error {
	if o.RatePerSec <= 0 || o.RatePerSec > 10000 {
		return fmt.Errorf("%w: RatePerSec=%d", model.ErrBadRequest, o.RatePerSec)
	}
	if o.IdemTTL <= 0 {
		return fmt.Errorf("%w: IdemTTL=%d", model.ErrBadRequest, o.IdemTTL)
	}
	if o.DrainCap < minDrainCap || o.DrainCap > maxDrainCap {
		return fmt.Errorf("%w: DrainCap=%s 超出合法窗口 [%s,%s]",
			model.ErrBadRequest, o.DrainCap, minDrainCap, maxDrainCap)
	}
	if len(o.Tokens) == 0 {
		return fmt.Errorf("%w: Tokens 为空", model.ErrBadRequest)
	}
	return nil
}

// App 把路由、中间件、幂等表、排空器装在一起。
type App struct {
	Router *Router
	Idem   *Store
	Drain  *health.Drain
	Opt    Options
}

// New 建应用。
func New(opt Options) (*App, error) {
	if err := opt.validate(); err != nil {
		return nil, err
	}
	d, _ := health.NewDrain()
	return &App{
		Router: router.New(),
		Idem:   idem.New(seconds(opt.IdemTTL)),
		Drain:  d,
		Opt:    opt,
	}, nil
}

// Shutdown 按配置的硬上限执行停机排空，覆盖在途请求与后台任务。
// drained=false 表示触顶强杀，remaining 给出未完成工作量，必须记审计并触发补偿/续跑。
func (a *App) Shutdown() (drained bool, remaining health.Remaining) {
	return a.Drain.Shutdown(a.Opt.DrainCap)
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
