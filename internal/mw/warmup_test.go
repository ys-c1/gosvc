package mw_test

import (
	"testing"
	"time"

	"gosvc/internal/model"
	"gosvc/internal/mw"
	"gosvc/internal/warmup"
)

func serve(h model.Handler, req *model.Req) *model.Resp {
	c := model.NewCtx(req)
	h(c)
	return c.Resp
}

func testReq(path string) *model.Req {
	return &model.Req{Method: "GET", Path: path, Token: "t-demo", Tenant: "acme"}
}

// 预热门在预热期拒绝业务请求、结束后放行。
func TestWarmupGateBlocksThenAllows(t *testing.T) {
	start := time.Unix(0, 0)
	var now time.Time
	g := &warmup.Gate{Start: start, Warmup: 10 * time.Second}
	gate := mw.Warmup(g.Ready, func() time.Time { return now })

	calls := 0
	h := gate(func(c *model.Ctx) {
		calls++
		c.Resp.Code = 200
	})

	now = start.Add(3 * time.Second)
	if r := serve(h, testReq("/orders/1")); r.Code != 503 {
		t.Fatalf("预热期业务请求应 503，实为 %d", r.Code)
	}
	if calls != 0 {
		t.Fatalf("预热期不应进入处理器")
	}
	if string(serve(h, testReq("/orders/1")).Body) != "warming" {
		t.Fatal("预热期应返回 warming  body")
	}

	now = start.Add(10 * time.Second) // 边界时刻即就绪
	if r := serve(h, testReq("/orders/1")); r.Code != 200 {
		t.Fatalf("预热结束应 200，实为 %d", r.Code)
	}
	if calls != 1 {
		t.Fatalf("预热结束应进入处理器一次，实为 %d", calls)
	}
}

// WarmupPath 在预热期放行探针路径（健康检查），其余 503。
func TestWarmupPathAllowsProbeDuringWarmup(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	now := base
	g := &warmup.Gate{Start: base, Warmup: 60 * time.Second}
	gate := mw.WarmupPath("/health", g.Ready, func() time.Time { return now })

	h := gate(func(c *model.Ctx) { c.Resp.Code = 200; c.Resp.Body = []byte("ok") })

	now = base.Add(5 * time.Second)
	if r := serve(h, testReq("/health")); r.Code != 200 || string(r.Body) != "ok" {
		t.Fatalf("预热期探针应放行 200/ok，实为 %d/%q", r.Code, r.Body)
	}
	if r := serve(h, testReq("/orders/1")); r.Code != 503 {
		t.Fatalf("预热期业务路径应 503，实为 %d", r.Code)
	}
	now = base.Add(61 * time.Second)
	if r := serve(h, testReq("/orders/1")); r.Code != 200 {
		t.Fatalf("预热结束业务路径应 200，实为 %d", r.Code)
	}
}

// 不预热（Warmup=0）时门从不拦截。
func TestWarmupZeroIsPassthrough(t *testing.T) {
	g := &warmup.Gate{Start: time.Unix(0, 0), Warmup: 0}
	gate := mw.Warmup(g.Ready, time.Now)
	calls := 0
	h := gate(func(c *model.Ctx) { calls++; c.Resp.Code = 200 })
	for i := 0; i < 5; i++ {
		if r := serve(h, testReq("/x")); r.Code != 200 {
			t.Fatalf("不预热应全放行，第 %d 次为 %d", i+1, r.Code)
		}
	}
	if calls != 5 {
		t.Fatalf("应进入处理器 5 次，实为 %d", calls)
	}
}

// RateLimitSeeded 用满种子（Tw=0 的冷启动满桶）时，突发额度内全放行、
// 耗尽后 429；且桶表跨请求复用（中间件只构建一次），状态留在实例内存。
func TestRateLimitSeededFullBurstThenReject(t *testing.T) {
	rl := mw.RateLimitSeeded(5, 5, 5) // R=5/s，C=5，冷启动满种子 5
	h := rl(func(c *model.Ctx) { c.Resp.Code = 200 })

	codes := make([]int, 6)
	for i := range codes {
		codes[i] = serve(h, testReq("/x")).Code
	}
	if codes[0] != 200 || codes[1] != 200 || codes[2] != 200 || codes[3] != 200 || codes[4] != 200 {
		t.Fatalf("满桶 5 枚突发应全部 200，实际 codes=%v", codes)
	}
	if codes[5] != 429 {
		t.Fatalf("第 6 次应 429（桶已耗尽），实为 %d", codes[5])
	}
}

// RateLimitSeeded 用零种子（Tw≥C/R 的预热后空桶）时，首个请求即被限流：
// 预热把冷启动的满桶敞开窗口移到了入池之前。
func TestRateLimitSeededEmptyBucketRejectsImmediately(t *testing.T) {
	rl := mw.RateLimitSeeded(100, 100, 0) // R=100/s，C=100，预热后空种子
	h := rl(func(c *model.Ctx) { c.Resp.Code = 200 })
	if r := serve(h, testReq("/x")); r.Code != 429 {
		t.Fatalf("零种子桶首个请求应 429，实为 %d", r.Code)
	}
}

// RateLimit（不预热）等价于满桶种子 perSec，保持骨架原有行为。
func TestRateLimitDefaultIsFullBucket(t *testing.T) {
	rl := mw.RateLimit(3)
	h := rl(func(c *model.Ctx) { c.Resp.Code = 200 })
	for i := 0; i < 3; i++ {
		if r := serve(h, testReq("/x")); r.Code != 200 {
			t.Fatalf("满桶前 3 次应 200，第 %d 次为 %d", i+1, r.Code)
		}
	}
	if r := serve(h, testReq("/x")); r.Code != 429 {
		t.Fatalf("第 4 次应 429，实为 %d", r.Code)
	}
}
