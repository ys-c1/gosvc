package bench

import (
	"time"

	"gosvc/internal/model"
	"gosvc/internal/mw"
)

// Realtime 用真实墙钟压测一个桶：请求按 load/s 的节奏发出，直到窗口结束。
// 与 Run 的区别是时间来源为 time.Now，因此可以拿它核对虚拟压测与真实实现一致。
// 返回的 Duration 是首个请求到末个请求的实际跨度，避免调度抖动污染对照。
func Realtime(name string, l mw.Limit, load float64, d time.Duration) Result {
	res := Result{Tier: name, Rate: l.Rate, Capacity: l.Burst, Load: load, Duration: d}
	if load <= 0 || d <= 0 {
		return res
	}
	step := time.Duration(float64(time.Second) / load)
	if step < 1 {
		step = 1
	}

	limit := mw.RateLimitByTenant(func(string) mw.Limit { return l }, nil)
	h := mw.Chain(func(c *model.Ctx) { c.Resp.Code = 200 }, limit)

	start := time.Now()
	deadline := start.Add(d)
	var first, last time.Time
	for now := start; now.Before(deadline); now = now.Add(step) {
		if wait := time.Until(now); wait > 0 {
			time.Sleep(wait)
		}
		c := model.NewCtx(&model.Req{Tenant: name, Path: "/bench"})
		h(c)
		t := time.Now()
		if res.Sent == 0 {
			first = t
		}
		last = t
		res.Sent++
		if c.Resp.Code == 429 {
			res.Rejected++
		}
	}
	if !first.IsZero() {
		res.Duration = last.Sub(first)
	}
	return res
}
