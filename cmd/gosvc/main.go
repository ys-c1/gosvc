package main

import (
	"fmt"
	"os"
	"time"

	"gosvc/api"
	"gosvc/internal/bench"
	"gosvc/internal/health"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gosvc demo|tiers")
		os.Exit(2)
	}
	if os.Args[1] == "tiers" {
		tiersDemo()
		return
	}
	if os.Args[1] != "demo" {
		fmt.Fprintln(os.Stderr, "usage: gosvc demo|tiers")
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
	app.Router.Add("GET", "/health", func(c *api.Ctx) {
		c.Resp.Body = []byte("ok")
	})

	req := &api.Req{Method: "POST", Path: "/orders/42/pay", Token: "t-demo"}
	r1, hit1 := app.ServeIdempotent("key-42", req)
	r2, hit2 := app.ServeIdempotent("key-42", req)
	fmt.Printf("first=%d hit=%v body=%s\n", r1.Code, hit1, r1.Body)
	fmt.Printf("second=%d hit=%v body=%s\n", r2.Code, hit2, r2.Body)

	bad := &api.Req{Method: "POST", Path: "/orders/42/pay", Token: "nope"}
	fmt.Printf("unauth=%d\n", app.Serve(bad).Code)

	ok, detail := health.Aggregate(map[string]health.Check{
		"db": func() error { return nil },
	}, 50*1e6)
	fmt.Printf("health=%v %v idem=%d\n", ok, detail, app.Idem.Len())
}

// tiersDemo 打印白名单三档的参数、容量/速率比、四组压测对照与可反解搭配集合。
func tiersDemo() {
	tiers := bench.ExampleTiers()
	bench.PrintTiers(tiers)

	fmt.Println("\n=== 四组租户 × 五个压测时长（到达强度 300/s）===")
	rows := bench.Compare(bench.ExampleGroups(), tiers, 300, []time.Duration{
		1 * time.Second, 5 * time.Second, 30 * time.Second, 5 * time.Minute, 30 * time.Minute,
	})
	bench.Print(rows)

	fmt.Println("\n=== 速率{5,20,100} × 容量{25,100,500} 的可反解搭配集合 ===")
	grid := bench.Grid([]float64{5, 20, 100}, []float64{25, 100, 500})
	bench.PrintDisambiguation(grid, 300, []time.Duration{
		1 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second, 5 * time.Minute, 30 * time.Minute,
	})
}
