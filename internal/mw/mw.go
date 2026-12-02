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

// Bucket 是租户级令牌桶。
type Bucket struct {
	capacity float64
	rate     float64
	tokens   float64
	last     time.Time
}

// RateLimit 按租户限速，超额返回 429。桶在首次请求时按满容量建立
// （新实例冷启动自带 C=rate 的初始突发额度，对应 warmlab 里的满桶敞开窗口）。
func RateLimit(perSec int) model.Middleware {
	return RateLimitSeeded(perSec, float64(perSec), float64(perSec))
}

// RateLimitSeeded 与 RateLimit 相同，但桶补充速率、桶容量与新建租户桶的
// 初始令牌分别由 perSec、capacity、seed 给出。预热过的实例用
// seed=B(Tw)=max(0,C-R·Tw) 建桶，入池瞬间就不再拥有冷启动的满桶突发额度。
// seed 会被截断到 [0, capacity]；capacity<=0 时回退为 perSec。
// 中间件实例（及其桶表）必须只构建一次并跨请求复用，限流状态才留在实例内存里。
func RateLimitSeeded(perSec int, capacity, seed float64) model.Middleware {
	if capacity <= 0 {
		capacity = float64(perSec)
	}
	if seed < 0 {
		seed = 0
	}
	if seed > capacity {
		seed = capacity
	}
	buckets := map[string]*Bucket{}
	var mu sync.Mutex
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			key := c.Req.Tenant
			mu.Lock()
			b, ok := buckets[key]
			if !ok {
				b = &Bucket{capacity: capacity, rate: float64(perSec), tokens: seed, last: time.Now()}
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
