// Package mw 提供恢复、请求号、租户鉴权与限流四类中间件。
package mw

import (
	"strconv"
	"sync"
	"time"

	"gosvc/internal/model"
	"gosvc/internal/rl"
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

// Bucket 是租户级令牌桶。
type Bucket struct {
	capacity float64
	rate     float64
	tokens   float64
	last     time.Time
}

// RateLimit 按租户限速，超额返回 429。
func RateLimit(perSec int) model.Middleware {
	buckets := map[string]*Bucket{}
	var mu sync.Mutex
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			key := c.Req.Tenant
			mu.Lock()
			b, ok := buckets[key]
			if !ok {
				b = &Bucket{capacity: float64(perSec), rate: float64(perSec), tokens: float64(perSec), last: time.Now()}
				buckets[key] = b
			}
			now := time.Now()
			b.tokens += now.Sub(b.last).Seconds() * b.rate
			if b.tokens > b.capacity {
				b.tokens = b.capacity
			}
			b.last = now
			allowed := b.tokens >= 1
			if allowed {
				b.tokens--
			}
			mu.Unlock()
			if !allowed {
				c.Abort(429)
				return
			}
			next(c)
		}
	}
}

// WeightedRateLimit 按下游调用额度限速：每请求扣取 weightOf(c) 个额度，
// 额度不足或单请求重量超桶时返回 429。capacity 是下游依赖的调用容量（次/秒）。
// weightOf 由路由侧按批量接口的放大系数 W=B×f 给出，返回值必须为正。
func WeightedRateLimit(capacity int, weightOf func(*model.Ctx) int) model.Middleware {
	buckets := map[string]*rl.Limiter{}
	var mu sync.Mutex
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			key := c.Req.Tenant
			mu.Lock()
			b, ok := buckets[key]
			if !ok {
				b = rl.New(float64(capacity), float64(capacity), time.Now)
				buckets[key] = b
			}
			weight := weightOf(c)
			allowed, err := b.Allow(weight)
			mu.Unlock()
			if err != nil || !allowed {
				// 单请求放大系数超过容量，或当前额度不足：一律 429，下游不会被调用。
				c.Abort(429)
				return
			}
			next(c)
		}
	}
}
