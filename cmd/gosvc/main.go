package main

import (
	"fmt"
	"os"

	"gosvc/api"
	"gosvc/internal/detail"
	"gosvc/internal/health"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gosvc demo")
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
	// 订单详情：默认写死全量 40 字段；?view=core 只返回公共三字段（强制保留）。
	app.Router.Add("GET", "/orders/:id/detail", detail.Handler())

	full := app.Serve(&api.Req{Method: "GET", Path: "/orders/7/detail", Token: "t-demo"})
	core := app.Serve(&api.Req{Method: "GET", Path: "/orders/7/detail?view=core", Token: "t-demo"})
	fmt.Printf("detail full40: code=%d bytes=%d\n", full.Code, len(full.Body))
	fmt.Printf("detail core3 : code=%d bytes=%d body=%s\n", core.Code, len(core.Body), core.Body)
	badSel := app.Serve(&api.Req{Method: "GET", Path: "/orders/7/detail?fields=order_no,no_such_field", Token: "t-demo"})
	fmt.Printf("detail badfield: code=%d body=%s\n", badSel.Code, badSel.Body)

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
