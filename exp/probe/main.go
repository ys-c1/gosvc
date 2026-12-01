// 命令 probe 检查 api.Serve 每次请求是否真的经过限流。
package main

import (
	"fmt"

	"gosvc/api"
	"gosvc/internal/model"
	"gosvc/internal/mw"
)

func main() {
	app, err := api.New(api.DefaultOptions())
	if err != nil {
		panic(err)
	}
	app.Router.Add("POST", "/orders/:id/pay", func(*api.Ctx) {})

	allowed, throttled, other := 0, 0, 0
	for i := 0; i < 500; i++ {
		r := app.Serve(&api.Req{Method: "POST", Path: "/orders/1/pay", Token: "t-demo"})
		switch r.Code {
		case 200:
			allowed++
		case 429:
			throttled++
		default:
			other++
		}
	}
	fmt.Printf("api.Serve 连续 500 次：放行=%d 429=%d 其他=%d\n", allowed, throttled, other)

	// 同一中间件实例只构建一次，作为对照。
	lim := mw.RateLimit(10)(func(*model.Ctx) {})
	a, t := 0, 0
	for i := 0; i < 500; i++ {
		ctx := model.NewCtx(&model.Req{Tenant: "acme"})
		lim(ctx)
		if ctx.Resp.Code == 429 {
			t++
		} else {
			a++
		}
	}
	fmt.Printf("只构建一次的 mw.RateLimit：放行=%d 429=%d\n", a, t)

	// 两次 Serve 都创建新桶表，验证桶表是否随请求重置。
	for i := 0; i < 3; i++ {
		r := app.Serve(&api.Req{Method: "POST", Path: "/orders/1/pay", Token: "t-demo"})
		fmt.Printf("第 %d 次独立 Serve：%d\n", i+1, r.Code)
	}
}
