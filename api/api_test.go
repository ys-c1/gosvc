package api

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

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

// TestIdempotentConcurrentCoalesce 走完整 Serve 链（鉴权+限流+路由），
// C=16 个各自独立的 Req 共用同一幂等键：业务只执行一次，空响应为 0。
func TestIdempotentConcurrentCoalesce(t *testing.T) {
	opt := DefaultOptions()
	opt.RatePerSec = 10000 // 避免令牌桶在突发并发下返回 429，干扰幂等观测
	a, err := New(opt)
	if err != nil {
		t.Fatal(err)
	}
	var runs int64
	a.Router.Add("POST", "/orders/:id/pay", func(c *Ctx) {
		atomic.AddInt64(&runs, 1)
		time.Sleep(20 * time.Millisecond)
		c.Resp.Body = []byte("paid-concurrent")
	})

	const c = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	var empty int64
	for i := 0; i < c; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := &Req{Method: "POST", Path: "/orders/9/pay", Token: "t-demo"}
			r, hit := a.ServeIdempotent("concurrent-key", req)
			if r == nil || r.Code != 200 || string(r.Body) != "paid-concurrent" {
				atomic.AddInt64(&empty, 1)
				t.Errorf("异常响应 code=%d body=%q hit=%v", r.Code, r.Body, hit)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := atomic.LoadInt64(&runs); got != 1 {
		t.Fatalf("集成层业务应只执行 1 次，实为 %d", got)
	}
	if got := atomic.LoadInt64(&empty); got != 0 {
		t.Fatalf("集成层空响应应为 0，实为 %d", got)
	}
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
