package mw

import (
	"time"

	"gosvc/internal/model"
	"gosvc/internal/warmup"
)

// Warmup 是实例的预热门：进程启动后先处于 warming 阶段，预热结束前
// 除探针外的请求一律返回 503，网关/负载均衡据此把该实例继续留在流量池外。
//
// ready 判断 now 时刻是否已过预热期；now 为 nil 时用 time.Now。
// 门对应的 ready/时钟闭包必须随中间件只构建一次，才能与 App 同寿命。
func Warmup(ready func(time.Time) bool, now func() time.Time) model.Middleware {
	if now == nil {
		now = time.Now
	}
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			if ready(now()) {
				next(c)
				return
			}
			c.Abort(503)
			c.Set("warming", "true")
			c.Resp.Body = []byte("warming")
		}
	}
}

// WarmupPath 是带探针白名单的预热门：预热期只有 path 精确匹配的请求放行
// （健康检查需要可观测、可被网关探活），其余请求 503。path 为空时等同于 Warmup。
// 注意探针请求仍会经过其后的鉴权与限流中间件。
func WarmupPath(path string, ready func(time.Time) bool, now func() time.Time) model.Middleware {
	if now == nil {
		now = time.Now
	}
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			if ready(now()) || (path != "" && c.Req.Path == path) {
				next(c)
				return
			}
			c.Abort(503)
			c.Set("warming", "true")
			c.Resp.Body = []byte("warming")
		}
	}
}

// WarmupFromGate 是 Warmup 的便捷形式，直接绑定 warmup.Gate。
func WarmupFromGate(g *warmup.Gate) model.Middleware {
	return Warmup(g.Ready, time.Now)
}
