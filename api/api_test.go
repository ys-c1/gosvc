package api

import "testing"

func newApp(t *testing.T) *App {
	t.Helper()
	a, err := New(DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	a.Router.Add("POST", "/orders/:id/pay", func(c *Ctx) {
		c.Resp.Body = []byte("paid")
	})
	return a
}

func TestAuthRejects(t *testing.T) {
	a := newApp(t)
	if got := a.Serve(&Req{Method: "POST", Path: "/orders/1/pay", Token: "bad"}).Code; got != 401 {
		t.Fatalf("未鉴权应为 401，实为 %d", got)
	}
}

func TestRouteVars(t *testing.T) {
	a := newApp(t)
	r := a.Serve(&Req{Method: "POST", Path: "/orders/77/pay", Token: "t-demo"})
	if r.Code != 200 {
		t.Fatalf("应为 200，实为 %d", r.Code)
	}
}

func TestIdempotentReuse(t *testing.T) {
	a := newApp(t)
	req := &Req{Method: "POST", Path: "/orders/9/pay", Token: "t-demo"}
	_, hit1 := a.ServeIdempotent("k1", req)
	_, hit2 := a.ServeIdempotent("k1", req)
	if hit1 || !hit2 {
		t.Fatalf("第二次应命中缓存：hit1=%v hit2=%v", hit1, hit2)
	}
}

func TestNotFound(t *testing.T) {
	a := newApp(t)
	if got := a.Serve(&Req{Method: "GET", Path: "/nope", Token: "t-demo"}).Code; got != 404 {
		t.Fatalf("应为 404，实为 %d", got)
	}
}

// 限流中间件必须在 New 里构造一次；若每次请求重建桶表，任何请求都能通过。
func TestRateLimitPersistsAcrossRequests(t *testing.T) {
	opt := DefaultOptions()
	opt.RatePerSec = 5
	opt.BurstFactor = 1 // 容量 = 5
	opt.Tokens = map[string]string{"tok": "tenant-a"}
	a, err := New(opt)
	if err != nil {
		t.Fatal(err)
	}
	a.Router.Add("POST", "/pay", func(c *Ctx) {})
	rej := 0
	for i := 0; i < 50; i++ {
		if a.Serve(&Req{Method: "POST", Path: "/pay", Token: "tok"}).Code == 429 {
			rej++
		}
	}
	if rej != 45 {
		t.Fatalf("容量 5、瞬间发 50 次应拒绝 45 次，实为 %d", rej)
	}
}

// 档位只改限流速率：容量 = 速率 × BurstFactor，各档突发额度随之不同。
func TestTierLimits(t *testing.T) {
	opt := DefaultOptions().WithTiers()
	opt.Tokens = map[string]string{"tb": "tenant-b", "tp": "tenant-p"}
	opt.TenantTier = map[string]string{"tenant-b": "basic", "tenant-p": "premium"}
	a, err := New(opt)
	if err != nil {
		t.Fatal(err)
	}
	a.Router.Add("POST", "/pay", func(c *Ctx) {})

	for _, tc := range []struct {
		token  string
		tenant string
		tier   string
		burst  int
	}{
		{"tb", "tenant-b", "basic", 25},
		{"tp", "tenant-p", "premium", 500},
	} {
		if got := a.Opt.Tier(tc.tenant); got != tc.tier {
			t.Fatalf("%s 应属 %s 档，实为 %q", tc.tenant, tc.tier, got)
		}
		rej := 0
		for i := 0; i < 600; i++ {
			if a.Serve(&Req{Method: "POST", Path: "/pay", Token: tc.token}).Code == 429 {
				rej++
			}
		}
		if want := 600 - tc.burst; rej != want {
			t.Fatalf("%s 应拒绝 %d 次，实为 %d", tc.tier, want, rej)
		}
	}
}

// 未列入白名单的租户退回默认档。
func TestUnlistedTenantFallsBackToDefault(t *testing.T) {
	opt := DefaultOptions().WithTiers()
	opt.RatePerSec = 7
	if got := opt.TierRate("nobody"); got != 7 {
		t.Fatalf("未知租户应使用默认速率 7，实为 %d", got)
	}
	lim := opt.Limit("nobody")
	if lim.Rate != 7 || lim.Burst != 35 {
		t.Fatalf("默认档限流参数应为 7/35，实为 %v", lim)
	}
}
