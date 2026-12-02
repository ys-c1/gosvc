package api

import (
	"testing"
	"time"
)

// warmupApp 建一个带可控时钟、R/C 与预热秒数的 App，并注册探针与业务路由。
func warmupApp(t *testing.T, rate, capacity, warmupSec int, clock func() time.Time) *App {
	t.Helper()
	opt := DefaultOptions()
	opt.RatePerSec = rate
	opt.BucketCapacity = capacity
	opt.WarmupSec = warmupSec
	opt.Now = clock
	a, err := New(opt)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.Router.Add("GET", "/health", func(c *Ctx) {
		c.Resp.Body = []byte("ok")
	})
	a.Router.Add("POST", "/orders/:id/pay", func(c *Ctx) {
		c.Resp.Body = []byte("paid")
	})
	return a
}

func businessReq() *Req {
	return &Req{Method: "POST", Path: "/orders/7/pay", Token: "t-demo"}
}

// 真实 Serve 路径上的预热门生命周期（采用与 warmlab 同构的 R=100/C=1000、Tw=5s）：
// 预热期业务 503；探针经预热门白名单 + 鉴权 + 种子桶后 200；预热结束业务 200。
func TestServeWarmupGateLifecycle(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	cur := base
	a := warmupApp(t, 100, 1000, 5, func() time.Time { return cur })

	cur = base.Add(2 * time.Second) // 仍在 5s 预热期内
	r := a.Serve(businessReq())
	if r.Code != 503 || string(r.Body) != "warming" {
		t.Fatalf("预热期业务请求应 503/warming，实为 %d/%q", r.Code, r.Body)
	}

	// 探针路径在预热期被预热门放行；其租户桶以 B(5)=1000-100*5=500 为种子，
	// 经过鉴权与限流后命中 /health。
	hp := &Req{Method: "GET", Path: "/health", Token: "t-demo"}
	if r := a.Serve(hp); r.Code != 200 || string(r.Body) != "ok" {
		t.Fatalf("预热期探针应 200/ok，实为 %d/%q", r.Code, r.Body)
	}

	cur = base.Add(6 * time.Second) // 预热结束（边界之后）
	if r := a.Serve(businessReq()); r.Code != 200 || string(r.Body) != "paid" {
		t.Fatalf("预热结束业务请求应 200/paid，实为 %d/%q", r.Code, r.Body)
	}
}

// 不预热的冷实例（C=R=5）：限流桶以满种子建立，且中间件链只构建一次——
// 同一租户连续 5 个请求吃光 5 枚初始突发令牌后，第 6 个被 429。
// 若链按请求重建（旧骨架的写法），桶表每次丢弃，所有请求都会 200。
func TestServeColdInstanceKeepsInMemoryBucketAcrossRequests(t *testing.T) {
	a := warmupApp(t, 5, 5, 0, nil)
	req := businessReq()
	codes := make([]int, 6)
	for i := range codes {
		codes[i] = a.Serve(req).Code
	}
	for i := 0; i < 5; i++ {
		if codes[i] != 200 {
			t.Fatalf("冷启动满桶第 %d 个请求应 200，codes=%v", i+1, codes)
		}
	}
	if codes[5] != 429 {
		t.Fatalf("第 6 个请求应被限流 429（内存桶状态跨请求存活），codes=%v", codes)
	}
}

// 预热 Tw≥C/R（R=5、C=5、Tw=1s ⇒ B=0）后入池：实例带着空桶接流量，
// 首个请求即受稳态速率约束（429），冷启动的满桶敞开窗口已被前移到预热期。
func TestServeWarmedInstanceEntersWithPrimedEmptyBucket(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	cur := base
	a := warmupApp(t, 5, 5, 1, func() time.Time { return cur })
	cur = base.Add(2 * time.Second) // 时钟越过 1s 预热期，门已就绪

	if r := a.Serve(businessReq()); r.Code != 429 {
		t.Fatalf("预热后空桶首个请求应 429，实为 %d", r.Code)
	}
}

// 非法 Options 应被 validate 拒绝。
func TestOptionsRejectBadWarmupAndCapacity(t *testing.T) {
	opt := DefaultOptions()
	opt.WarmupSec = -1
	if _, err := New(opt); err == nil {
		t.Fatal("WarmupSec<0 应报错")
	}
	opt = DefaultOptions()
	opt.BucketCapacity = -2
	if _, err := New(opt); err == nil {
		t.Fatal("BucketCapacity<0 应报错")
	}
}
