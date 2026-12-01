package api

import (
	"strings"
	"testing"

	"gosvc/internal/health"
)

func TestReadyHandlerThreeStatesThroughServe(t *testing.T) {
	a, err := New(DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	tr := health.NewTracker()
	a.Router.Add("GET", "/readyz", ReadyHandler(tr))
	a.Router.Add("GET", "/healthz", HealthzHandler())
	a.Router.Add("POST", "/orders/:id/pay", func(c *Ctx) {
		c.Resp.Code = 200
		c.Resp.Body = []byte("paid")
	})

	// 启动瞬间：无 token 也能访问探针（探针绕过鉴权中间件），状态 unknown + 503。
	r := a.Serve(&Req{Method: "GET", Path: "/readyz"})
	if r.Code != 503 {
		t.Fatalf("Unknown 应返回 503，实为 %d", r.Code)
	}
	if r.Headers["X-Ready-State"] != "unknown" {
		t.Fatalf("X-Ready-State 应为 unknown，实为 %q", r.Headers["X-Ready-State"])
	}
	if !strings.Contains(string(r.Body), `"state":"unknown"`) || !strings.Contains(string(r.Body), "checks_pending") {
		t.Fatalf("响应体应显式携带 unknown 与原因，实为 %s", r.Body)
	}

	// 存活探针恒 200。
	h := a.Serve(&Req{Method: "GET", Path: "/healthz"})
	if h.Code != 200 || !strings.Contains(string(h.Body), "alive") {
		t.Fatalf("/healthz 应 200 alive，实为 %d %s", h.Code, h.Body)
	}

	// 首轮全过 -> ready + 200。
	tr.Observe(health.RoundReport{Round: 1, Checks: map[string]string{"db": "ok", "cache": "ok", "mq": "ok"}})
	r = a.Serve(&Req{Method: "GET", Path: "/readyz"})
	if r.Code != 200 || r.Headers["X-Ready-State"] != "ready" {
		t.Fatalf("Ready 应 200 + header ready，实为 code=%d header=%q body=%s", r.Code, r.Headers["X-Ready-State"], r.Body)
	}
	if !strings.Contains(string(r.Body), `"passed":3`) {
		t.Fatalf("ready 报文应含 passed=3，实为 %s", r.Body)
	}

	// 运行期超时 -> unhealthy + 503 + 明细。
	tr.Observe(health.RoundReport{Round: 2, Checks: map[string]string{"db": "timeout", "cache": "ok", "mq": "ok"}})
	r = a.Serve(&Req{Method: "GET", Path: "/readyz"})
	if r.Code != 503 || r.Headers["X-Ready-State"] != "unhealthy" {
		t.Fatalf("Unhealthy 应 503 + header unhealthy，实为 code=%d", r.Code)
	}
	if !strings.Contains(string(r.Body), `"db":"timeout"`) {
		t.Fatalf("unhealthy 报文应带 db=timeout 明细，实为 %s", r.Body)
	}

	// 业务路由仍然强制鉴权：无 token -> 401（探针绕过不等于业务开放）。
	biz := a.Serve(&Req{Method: "POST", Path: "/orders/1/pay"})
	if biz.Code != 401 {
		t.Fatalf("业务路由无 token 应 401，实为 %d", biz.Code)
	}
	bizOK := a.Serve(&Req{Method: "POST", Path: "/orders/1/pay", Token: "t-demo"})
	if bizOK.Code != 200 {
		t.Fatalf("带 token 业务路由应 200，实为 %d", bizOK.Code)
	}
}

func TestIsProbePath(t *testing.T) {
	if !IsProbePath("/readyz") || !IsProbePath("/healthz") {
		t.Fatal("探针路径识别错误")
	}
	if IsProbePath("/health") || IsProbePath("/orders/1/pay") {
		t.Fatal("非探针路径被误判")
	}
}
