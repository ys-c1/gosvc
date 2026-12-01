// Package mw 提供恢复、请求号、租户鉴权与限流四类中间件。
package mw

import (
	"strconv"
	"sync"
	"time"

	"gosvc/internal/model"
)

// Chain 按声明顺序由外到内包装。
func Chain(h model.Handler, mws ...model.Middleware) model.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// Recover 捕获 panic 并转成 500。
func Recover() model.Middleware {
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			defer func() {
				if r := recover(); r != nil {
					c.Abort(500)
					c.Set("panic", "recovered")
				}
			}()
			next(c)
		}
	}
}

// RequestID 给每个请求一个递增编号，写进上下文键 req_id。
func RequestID() model.Middleware {
	var n int
	var mu sync.Mutex
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			mu.Lock()
			n++
			id := n
			mu.Unlock()
			c.Set("req_id", strconv.Itoa(id))
			next(c)
		}
	}
}

// TenantAuth 用 token 查租户，未命中直接 401。
func TenantAuth(tokens map[string]string) model.Middleware {
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			tenant, ok := tokens[c.Req.Token]
			if !ok {
				c.Abort(401)
				return
			}
			c.Req.Tenant = tenant
			c.Set("tenant", tenant)
			next(c)
		}
	}
}

// Limit 描述一个租户令牌桶：Rate 是每秒补充的令牌数，Burst 是桶容量。
// 容量决定瞬时突发，速率决定持续吞吐；两者相互独立。
type Limit struct {
	Rate  float64
	Burst float64
}

// DefaultBurstSeconds 是默认的“容量 = 速率 × 秒数”。
const DefaultBurstSeconds = 5

// Bucket 是租户级令牌桶。
type Bucket struct {
	limit  Limit
	tokens float64
	last   time.Time
}

// bucketEpsilon 吸收浮点累加漂移，避免恰好用完时被判为不足一枚。
const bucketEpsilon = 1e-9

// allow 按经过时间补充令牌后尝试取一枚；容量封顶在 Burst。
func (b *Bucket) allow(now time.Time) bool {
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * b.limit.Rate
		if b.tokens > b.limit.Burst {
			b.tokens = b.limit.Burst
		}
	}
	b.last = now
	if b.tokens >= 1-bucketEpsilon {
		b.tokens--
		return true
	}
	return false
}

// RateLimit 是固定参数的简单形式：容量取速率自身，便于独立使用。
func RateLimit(perSec int) model.Middleware {
	l := Limit{Rate: float64(perSec), Burst: float64(perSec)}
	return RateLimitByTenant(func(string) Limit { return l }, nil)
}

// RateLimitByTenant 按租户取桶参数并限速，超额返回 429。
// limitFor 在每次请求时调用，返回该租户的速率与容量；now 为 nil 时用 time.Now。
// 中间件闭包持有桶表，必须只构造一次，否则桶状态会随请求重建。
func RateLimitByTenant(limitFor func(tenant string) Limit, now func() time.Time) model.Middleware {
	if now == nil {
		now = time.Now
	}
	buckets := map[string]*Bucket{}
	var mu sync.Mutex
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			key := c.Req.Tenant
			l := limitFor(key)
			if l.Burst < 1 {
				l.Burst = 1
			}
			if l.Rate < 0 {
				l.Rate = 0
			}
			t := now()
			mu.Lock()
			b, ok := buckets[key]
			if !ok {
				b = &Bucket{limit: l, tokens: l.Burst, last: t}
				buckets[key] = b
			}
			allowed := b.allow(t)
			mu.Unlock()
			if !allowed {
				c.Abort(429)
				return
			}
			next(c)
		}
	}
}
