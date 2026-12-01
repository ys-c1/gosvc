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
