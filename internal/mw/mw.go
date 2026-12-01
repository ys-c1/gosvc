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
				c.Set("auth", "invalid")
				c.Abort(401)
				return
			}
			c.Req.Tenant = tenant
			c.Set("tenant", tenant)
			c.Set("auth", "ok")
			c.Set("tenant_source", "token")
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
//
// 桶键是 c.Req.Tenant；若限流排在鉴权之前，所有请求的桶键都是空串，
// 即全部租户共用一个匿名桶。限流器会把解析结果写入上下文键 limiter
// （allow / deny）与 bucket_key，供审计记录。
func RateLimit(perSec int) model.Middleware {
	return RateLimitWithClock(perSec, time.Now)
}

// RateLimitWithClock 与 RateLimit 相同，但时间源可注入（实验里用虚拟时钟）。
func RateLimitWithClock(perSec int, now func() time.Time) model.Middleware {
	buckets := map[string]*Bucket{}
	var mu sync.Mutex
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			key := c.Req.Tenant
			mu.Lock()
			b, ok := buckets[key]
			if !ok {
				b = &Bucket{capacity: float64(perSec), rate: float64(perSec), tokens: float64(perSec), last: now()}
				buckets[key] = b
			}
			at := now()
			b.tokens += at.Sub(b.last).Seconds() * b.rate
			if b.tokens > b.capacity {
				b.tokens = b.capacity
			}
			b.last = at
			allowed := b.tokens >= 1
			if allowed {
				b.tokens--
			}
			mu.Unlock()
			bucketKey := key
			if bucketKey == "" {
				bucketKey = "anonymous"
			}
			c.Set("bucket_key", bucketKey)
			if !allowed {
				c.Set("limiter", "deny")
				c.Abort(429)
				return
			}
			c.Set("limiter", "allow")
			next(c)
		}
	}
}
