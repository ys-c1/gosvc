// Package api 是 gosvc 的对外入口。
package api

import (
	"fmt"
	"time"

	"gosvc/internal/idem"
	"gosvc/internal/model"
	"gosvc/internal/mw"
	"gosvc/internal/router"
	"gosvc/internal/warmup"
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
	RatePerSec     int               // 每租户每秒令牌补充速率 R，默认 10
	BucketCapacity int               // 令牌桶容量 C（冷启动初始突发额度）；0 时取 RatePerSec（骨架默认 C=R）
	IdemTTL        int               // 幂等键存活秒数，默认 60
	WarmupSec      int               // 实例预热秒数 Tw，默认 0（不预热）；预热期只放行探针路径
	Now            func() time.Time  // 时钟注入（测试用）；nil 时用 time.Now
	Tokens         map[string]string // token -> tenant
}

// DefaultOptions 返回默认参数。
func DefaultOptions() Options {
	return Options{RatePerSec: 10, BucketCapacity: 0, IdemTTL: 60, WarmupSec: 0, Tokens: map[string]string{"t-demo": "acme"}}
}

func (o Options) validate() error {
	if o.RatePerSec <= 0 || o.RatePerSec > 10000 {
		return fmt.Errorf("%w: RatePerSec=%d", model.ErrBadRequest, o.RatePerSec)
	}
	if o.BucketCapacity < 0 || o.BucketCapacity > 1_000_000 {
		return fmt.Errorf("%w: BucketCapacity=%d", model.ErrBadRequest, o.BucketCapacity)
	}
	if o.IdemTTL <= 0 {
		return fmt.Errorf("%w: IdemTTL=%d", model.ErrBadRequest, o.IdemTTL)
	}
	if o.WarmupSec < 0 || o.WarmupSec > 86400 {
		return fmt.Errorf("%w: WarmupSec=%d", model.ErrBadRequest, o.WarmupSec)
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
	Gate   *warmup.Gate       // 实例预热门；WarmupSec=0 时一启动即就绪
	mws    []model.Middleware // 状态型中间件只构建一次，桶表/请求号/门状态跨请求存活
	probe  string             // 预热期仍可访问的探针路径
}

// New 建应用。中间件链（含限流桶表与预热门）在此一次性构建，
// 之后每次 Serve 只把匹配到的路由处理器包进同一条链。
func New(opt Options) (*App, error) {
	if err := opt.validate(); err != nil {
		return nil, err
	}
	now := opt.Now
	if now == nil {
		now = time.Now
	}
	a := &App{
		Router: router.New(),
		Idem:   idem.New(seconds(opt.IdemTTL)),
		Opt:    opt,
		probe:  "/health",
	}
	a.Gate = &warmup.Gate{Start: now(), Warmup: seconds(opt.WarmupSec)}
	capacity := float64(opt.BucketCapacity)
	if capacity <= 0 {
		capacity = float64(opt.RatePerSec)
	}
	seed := warmupSeed(opt.RatePerSec, capacity, opt.WarmupSec)
	a.mws = []model.Middleware{
		mw.Recover(),
		mw.RequestID(),
		mw.WarmupPath(a.probe, a.Gate.Ready, now),
		mw.TenantAuth(opt.Tokens),
		mw.RateLimitSeeded(opt.RatePerSec, capacity, seed),
	}
	return a, nil
}

// warmupSeed 返回预热 Tw 秒后入池瞬间桶内应剩的初始突发额度
// B(Tw)=max(0, C-R·Tw)，与 internal/warmup 的解析公式同源。
// Tw=0 时即满桶 C，与 mw.RateLimit 的冷启动行为一致；Tw≥C/R 后为 0。
func warmupSeed(ratePerSec int, capacity float64, warmupSec int) float64 {
	return warmup.Spec{
		RatePerSec: float64(ratePerSec),
		Capacity:   capacity,
	}.ColdQuota(float64(warmupSec))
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
	mw.Chain(h, a.mws...)(c)
	return c.Resp
}

// ServeIdempotent 在 Serve 外面套一层幂等：同键只执行一次。
func (a *App) ServeIdempotent(key string, req *Req) (*Resp, bool) {
	return a.Idem.Do(key, func() *Resp { return a.Serve(req) })
}
