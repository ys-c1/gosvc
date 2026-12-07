package api

import (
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

func TestDefaultDrainCap(t *testing.T) {
	if got := DefaultOptions().DrainCap; got != DefaultDrainCap {
		t.Fatalf("默认排空硬上限应为 60s，实为 %v", got)
	}
	if DefaultDrainCap != 60*time.Second {
		t.Fatalf("默认值被改动：%v", DefaultDrainCap)
	}
}

func TestDrainCapValidation(t *testing.T) {
	for _, bad := range []time.Duration{0, time.Second, time.Minute * 11} {
		opt := DefaultOptions()
		opt.DrainCap = bad
		if _, err := New(opt); err == nil {
			t.Fatalf("非法排空上限 %v 必须被拒绝", bad)
		}
	}
	opt := DefaultOptions()
	opt.DrainCap = 30 * time.Second
	if _, err := New(opt); err != nil {
		t.Fatalf("合法上限被拒：%v", err)
	}
}

func TestShutdownDrainsInflightRequest(t *testing.T) {
	a := newApp(t)
	if !a.Drain.Enter() {
		t.Fatal("应允许请求进入")
	}
	go func() {
		time.Sleep(10 * time.Millisecond)
		a.Drain.Leave()
	}()
	drained, rem := a.Shutdown()
	if !drained || rem.Requests != 0 || rem.Tasks != 0 {
		t.Fatalf("在途请求应在硬上限内排空：drained=%v rem=%+v", drained, rem)
	}
	if !a.Drain.Draining() {
		t.Fatal("停机后应保持停机态，拒绝新请求")
	}
}
