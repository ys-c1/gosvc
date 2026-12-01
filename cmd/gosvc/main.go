package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"gosvc/api"
	"gosvc/internal/deps"
	"gosvc/internal/health"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gosvc demo")
		os.Exit(2)
	}
	if os.Args[1] != "demo" {
		fmt.Fprintln(os.Stderr, "unknown command:", os.Args[1])
		os.Exit(2)
	}

	app, err := api.New(api.DefaultOptions())
	if err != nil {
		fmt.Fprintln(os.Stderr, "init failed:", err)
		os.Exit(1)
	}
	app.Router.Add("POST", "/orders/:id/pay", func(c *api.Ctx) {
		c.Set("order", c.Req.Vars["id"])
		c.Resp.Body = []byte("paid " + c.Req.Vars["id"])
	})

	// 真实三态就绪探针：三项示例依赖 db/cache/mq，超时 200ms。
	// 依赖用真实时钟模拟启动连接延迟（40/90/160ms）。
	fleet := deps.NewFleet(160*time.Millisecond, 90*time.Millisecond, 40*time.Millisecond)
	tracker := health.NewTracker()
	app.Router.Add("GET", "/readyz", api.ReadyHandler(tracker))
	app.Router.Add("GET", "/healthz", api.HealthzHandler())

	// 1) 启动瞬间、首轮检查尚未开始：/readyz 必须自证为 unknown（HTTP 503），
	//    而不是 unhealthy，更不是 200 ok。
	before := app.Serve(&api.Req{Method: "GET", Path: "/readyz"})
	fmt.Printf("[startup-instant] /readyz code=%d header=%s body=%s tracker=%s\n",
		before.Code, before.Headers["X-Ready-State"], before.Body, tracker.State())

	// 2) 跑检查循环（首轮同步执行；这里用 RunUntilReady 等结论）。
	checker := health.NewChecker(fleet.Checks(), 200*time.Millisecond, tracker,
		health.WithInterval(10*time.Millisecond),
		health.WithOnRound(func(r health.RoundReport) {
			fmt.Printf("[round %d] state=%s duration=%s checks=%v\n", r.Round, r.State, r.Duration, r.Checks)
		}),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if !checker.RunUntilReady(ctx, 2*time.Second) {
		fmt.Fprintln(os.Stderr, "等待 Ready 超时")
		os.Exit(1)
	}

	// 3) 就绪后 /readyz -> 200 state=ready。
	after := app.Serve(&api.Req{Method: "GET", Path: "/readyz"})
	fmt.Printf("[ready] /readyz code=%d header=%s body=%s\n", after.Code, after.Headers["X-Ready-State"], after.Body)
	live := app.Serve(&api.Req{Method: "GET", Path: "/healthz"})
	fmt.Printf("[liveness] /healthz code=%d body=%s\n", live.Code, live.Body)

	// 4) 既有骨架能力演示：幂等、鉴权。
	req := &api.Req{Method: "POST", Path: "/orders/42/pay", Token: "t-demo"}
	r1, hit1 := app.ServeIdempotent("key-42", req)
	r2, hit2 := app.ServeIdempotent("key-42", req)
	fmt.Printf("first=%d hit=%v body=%s\n", r1.Code, hit1, r1.Body)
	fmt.Printf("second=%d hit=%v body=%s\n", r2.Code, hit2, r2.Body)

	bad := &api.Req{Method: "POST", Path: "/orders/42/pay", Token: "nope"}
	fmt.Printf("unauth=%d\n", app.Serve(bad).Code)
	fmt.Printf("idem=%d\n", app.Idem.Len())

	fmt.Println("\n滚动发布实证请运行: go run ./cmd/evidence && go run ./cmd/reconcile")
}
