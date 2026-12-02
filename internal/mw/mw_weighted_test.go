package mw

import (
	"testing"

	"gosvc/internal/model"
)

// downstream 记录处理器实际触发的下游调用次数，模拟依赖监控计数器。
type downstream struct{ calls int }

func newCtx(token string) *model.Ctx {
	return model.NewCtx(&model.Req{Method: "POST", Path: "/batch", Token: token, Tenant: "acme"})
}

// 通过中间件链跑 n 个请求，weight 为每请求的放大系数，返回 200/429 计数与下游调用数。
// entryQ 是普通入口限流的请求级配额，capacity 是下游依赖的调用容量（加权限流桶额度）。
func drive(t *testing.T, n, weight, entryQ, capacity int, weighted bool) (ok, rejected, calls int) {
	t.Helper()
	d := &downstream{}
	h := func(c *model.Ctx) { d.calls += weight }
	var chain model.Handler
	if weighted {
		chain = Chain(h, WeightedRateLimit(capacity, func(*model.Ctx) int { return weight }))
	} else {
		// 普通入口限流：请求级配额 entryQ，每请求固定 1 令牌。
		chain = Chain(h, RateLimit(entryQ))
	}
	for i := 0; i < n; i++ {
		c := newCtx("t-demo")
		chain(c)
		switch c.Resp.Code {
		case 200:
			ok++
		case 429:
			rejected++
		default:
			t.Fatalf("意外状态码 %d", c.Resp.Code)
		}
	}
	return ok, rejected, d.calls
}

// 事故参数：每请求放大系数 W=1000（批量 B=10 × 单项 f=100），突发 20 请求，
// 下游容量 1000 调用/窗口。
func TestNaiveVsWeightedOnRealChain(t *testing.T) {
	// 普通入口限流（配额 20 请求/窗口）：20 个请求全放行，下游被打 20×1000=20000 次 = 20×容量。
	ok, rej, calls := drive(t, 20, 1000, 20, 1000, false)
	if ok != 20 || rej != 0 || calls != 20000 {
		t.Fatalf("普通入口限流应 20 放 0 拒、下游 20000，实为 %d 放 %d 拒 %d 调用", ok, rej, calls)
	}

	// 加权限流（容量 1000 调用/窗口）：只放进 1 个请求，下游恰好 1000，其余 429。
	ok, rej, calls = drive(t, 20, 1000, 20, 1000, true)
	if ok != 1 || rej != 19 || calls != 1000 {
		t.Fatalf("加权限流应 1 放 19 拒、下游 1000，实为 %d 放 %d 拒 %d 调用", ok, rej, calls)
	}
}

// 单请求放大系数超过下游容量：加权限流直接 429，下游零调用（需先收紧批量大小）。
func TestWeightedRejectsOversizedRequest(t *testing.T) {
	ok, rej, calls := drive(t, 3, 2500, 10, 1000, true) // W=2500 > C=1000
	if ok != 0 || rej != 3 || calls != 0 {
		t.Fatalf("超尺寸请求应全部 429 且下游零调用，实为 %d 放 %d 拒 %d 调用", ok, rej, calls)
	}
}

// 小批量误伤：重请求先吃满额度，紧随其后的轻请求全部 429。
func TestWeightedCollateralDamage(t *testing.T) {
	d := &downstream{}
	chain := Chain(func(c *model.Ctx) {
		d.calls += atoi(c.Get("w"))
	}, WeightedRateLimit(1000, func(c *model.Ctx) int { return atoi(c.Get("w")) }))

	heavy := newCtx("t-demo")
	heavy.Set("w", "1000") // 重批量请求 W=1000
	chain(heavy)           // 吃掉全部 1000 额度

	for i := 0; i < 9; i++ {
		c := newCtx("t-demo")
		c.Set("w", "50") // 小批量轻请求 W=50
		chain(c)
		if c.Resp.Code != 429 {
			t.Fatalf("轻请求 %d 应被误伤为 429，实为 %d", i, c.Resp.Code)
		}
	}
	if heavy.Resp.Code != 200 || d.calls != 1000 {
		t.Fatalf("应 1 个重请求 200、下游 1000，实为 code=%d 调用=%d", heavy.Resp.Code, d.calls)
	}
}

func atoi(s string) int {
	n := 0
	for _, ch := range s {
		n = n*10 + int(ch-'0')
	}
	return n
}
