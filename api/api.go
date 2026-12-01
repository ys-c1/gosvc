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
	RatePerSec  int               // 默认档位每秒许可请求数，默认 10
	BurstFactor int               // 容量 = 速率 × BurstFactor，默认 5
	TierRates   map[string]int    // 档位名 -> 每秒速率；为空时只启用默认档
	TenantTier  map[string]string // 租户 -> 档位名
	IdemTTL     int               // 幂等键存活秒数，默认 60
	Tokens      map[string]string // token -> tenant
}

// DefaultOptions 返回默认参数。
func DefaultOptions() Options {
	return Options{
		RatePerSec:  10,
		BurstFactor: mw.DefaultBurstSeconds,
		IdemTTL:     60,
		Tokens:      map[string]string{"t-demo": "acme"},
	}
}

// WithTiers 填入示例三档：每秒 5/20/100，容量各取速率的五倍。
func (o Options) WithTiers() Options {
	if o.BurstFactor <= 0 {
		o.BurstFactor = mw.DefaultBurstSeconds
	}
	o.TierRates = map[string]int{"basic": 5, "standard": 20, "premium": 100}
	if o.TenantTier == nil {
		o.TenantTier = map[string]string{}
	}
	return o
}

// TierRate 返回租户所在档位的每秒速率；未配置档位时用 RatePerSec。
func (o Options) TierRate(tenant string) int {
	if o.TierRates == nil {
		return o.RatePerSec
	}
	name, ok := o.TenantTier[tenant]
	if !ok {
		return o.RatePerSec
	}
	rate, ok := o.TierRates[name]
	if !ok {
		return o.RatePerSec
	}
	return rate
}

// Limit 返回租户的桶参数：容量 = 速率 × BurstFactor。
func (o Options) Limit(tenant string) mw.Limit {
	rate := float64(o.TierRate(tenant))
	return mw.Limit{Rate: rate, Burst: rate * float64(o.burstFactor())}
}

// burstFactor 返回容量相对速率的倍数。
func (o Options) burstFactor() int {
	if o.BurstFactor <= 0 {
		return mw.DefaultBurstSeconds
	}
	return o.BurstFactor
}

// Tier 返回租户档位名，未配置时为空。
func (o Options) Tier(tenant string) string { return o.TenantTier[tenant] }

func (o Options) validate() error {
	if o.RatePerSec <= 0 || o.RatePerSec > 10000 {
		return fmt.Errorf("%w: RatePerSec=%d", model.ErrBadRequest, o.RatePerSec)
	}
	for name, rate := range o.TierRates {
		if rate <= 0 || rate > 10000 {
			return fmt.Errorf("%w: TierRates[%s]=%d", model.ErrBadRequest, name, rate)
		}
	}
	for tenant, name := range o.TenantTier {
		if len(o.TierRates) > 0 {
			if _, ok := o.TierRates[name]; !ok {
				return fmt.Errorf("%w: 租户 %s 的档位 %q 未定义", model.ErrBadRequest, tenant, name)
			}
		}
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
	mws    []Middleware
}

// New 建应用。
func New(opt Options) (*App, error) {
	if err := opt.validate(); err != nil {
		return nil, err
	}
	a := &App{Router: router.New(), Idem: idem.New(seconds(opt.IdemTTL)), Opt: opt}
	// 中间件在 New 里构造一次：桶表与请求号计数器随 App 存活。
	// 若放进 Serve，每次请求都会新建空桶，限流实际不生效。
	a.mws = []Middleware{
		mw.Recover(),
		mw.RequestID(),
		mw.TenantAuth(opt.Tokens),
		mw.RateLimitByTenant(func(tenant string) mw.Limit { return opt.Limit(tenant) }, nil),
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
	mw.Chain(h, a.mws...)(c)
	return c.Resp
}

// ServeIdempotent 在 Serve 外面套一层幂等：同键只执行一次。
func (a *App) ServeIdempotent(key string, req *Req) (*Resp, bool) {
	return a.Idem.Do(key, func() *Resp { return a.Serve(req) })
}
