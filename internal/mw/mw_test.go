package mw

import (
	"testing"
	"time"

	"gosvc/internal/model"
)

func clockFunc(start *time.Time) func() time.Time {
	return func() time.Time { return *start }
}

// serve 以给定虚拟时刻跑一次经过限流的请求，返回状态码。
func serve(m model.Middleware, tenant string, at *time.Time) int {
	h := Chain(func(c *model.Ctx) { c.Resp.Code = 200 }, m)
	c := model.NewCtx(&model.Req{Tenant: tenant, Path: "/x"})
	h(c)
	return c.Resp.Code
}

// 桶初始为满容量，容量为 Burst 个请求可一次性放行。
func TestBurstEqualsCapacity(t *testing.T) {
	now := time.Unix(0, 0)
	m := RateLimitByTenant(func(string) Limit { return Limit{Rate: 2, Burst: 5} }, clockFunc(&now))
	allowed := 0
	for i := 0; i < 20; i++ {
		if serve(m, "t", &now) == 200 {
			allowed++
		}
	}
	if allowed != 5 {
		t.Fatalf("同一时刻应恰好放行容量 5 次，实为 %d", allowed)
	}
}

// 速率决定稳态吞吐：补充 r 个令牌所需时间为 1/r 秒。
func TestRefillRate(t *testing.T) {
	now := time.Unix(0, 0)
	m := RateLimitByTenant(func(string) Limit { return Limit{Rate: 20, Burst: 100} }, clockFunc(&now))
	// 先耗尽。
	for i := 0; i < 100; i++ {
		serve(m, "t", &now)
	}
	if serve(m, "t", &now) != 429 {
		t.Fatal("耗尽后应拒绝")
	}
	now = now.Add(50 * time.Millisecond) // 20/s × 0.05s = 1 枚
	if serve(m, "t", &now) != 200 {
		t.Fatal("补 1 枚后应放行一次")
	}
	if serve(m, "t", &now) != 429 {
		t.Fatal("再取一枚应不足")
	}
}

// 同容量不同速率：突发阶段表现相同，持续阶段分开。
func TestCapacityAndRateAreIndependent(t *testing.T) {
	slowNow := time.Unix(0, 0)
	fastNow := time.Unix(0, 0)
	slow := RateLimitByTenant(func(string) Limit { return Limit{Rate: 1, Burst: 10} }, clockFunc(&slowNow))
	fast := RateLimitByTenant(func(string) Limit { return Limit{Rate: 10, Burst: 10} }, clockFunc(&fastNow))

	for i := 0; i < 10; i++ {
		if serve(slow, "t", &slowNow) != 200 || serve(fast, "t", &fastNow) != 200 {
			t.Fatalf("第 %d 次应在容量内放行", i+1)
		}
	}
	if serve(slow, "t", &slowNow) != 429 || serve(fast, "t", &fastNow) != 429 {
		t.Fatal("容量用尽后两档都应拒绝")
	}

	// 同样过去 1 秒：slow 补 1 枚，fast 补 10 枚。
	slowNow = slowNow.Add(time.Second)
	fastNow = fastNow.Add(time.Second)
	if serve(slow, "t", &slowNow) != 200 {
		t.Fatal("slow 应放行 1 次")
	}
	if serve(slow, "t", &slowNow) != 429 {
		t.Fatal("slow 第二枚应不足")
	}
	for i := 0; i < 10; i++ {
		if serve(fast, "t", &fastNow) != 200 {
			t.Fatalf("fast 第 %d 次应放行", i+1)
		}
	}
}

// 不同租户各用各的桶。
func TestTenantIsolation(t *testing.T) {
	now := time.Unix(0, 0)
	m := RateLimitByTenant(func(string) Limit { return Limit{Rate: 1, Burst: 1} }, clockFunc(&now))
	if serve(m, "a", &now) != 200 {
		t.Fatal("a 首次应放行")
	}
	if serve(m, "a", &now) != 429 {
		t.Fatal("a 第二次应拒绝")
	}
	if serve(m, "b", &now) != 200 {
		t.Fatal("b 不应受 a 影响")
	}
}

// 桶按租户懒创建，参数在首次请求时生效。
func TestLazyBuckets(t *testing.T) {
	now := time.Unix(0, 0)
	m := RateLimitByTenant(func(string) Limit { return Limit{Rate: 1, Burst: 2} }, clockFunc(&now))
	if serve(m, "x", &now) != 200 {
		t.Fatal("首次应放行")
	}
}
