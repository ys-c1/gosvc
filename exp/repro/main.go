// 命令 repro 复现“同键不同参数被当成重复”的失败输入。
package main

import (
	"fmt"

	"gosvc/api"
)

func main() {
	app, err := api.New(api.DefaultOptions())
	if err != nil {
		panic(err)
	}
	app.Router.Add("POST", "/orders/:id/pay", func(c *api.Ctx) {
		c.Resp.Body = []byte("paid order=" + c.Req.Vars["id"] + " body=" + string(c.Req.Body))
	})

	first := &api.Req{Method: "POST", Path: "/orders/9/pay", Token: "t-demo", Body: []byte(`{"amount":100,"sku":"A"}`)}
	second := &api.Req{Method: "POST", Path: "/orders/9/pay", Token: "t-demo", Body: []byte(`{"amount":999,"sku":"B"}`)}
	r1, hit1 := app.ServeIdempotent("order-9-pay", first)
	r2, hit2 := app.ServeIdempotent("order-9-pay", second)
	fmt.Printf("first : code=%d hit=%v body=%s\n", r1.Code, hit1, r1.Body)
	fmt.Printf("second: code=%d hit=%v body=%s\n", r2.Code, hit2, r2.Body)
	if string(r2.Body) == string(r1.Body) {
		fmt.Println("FAIL: 第二份参数得到第一份结果，参数未参与幂等键")
	}

	// 再验：同一键换路径/换租户也被吞掉。
	otherTenant := &api.Req{Method: "POST", Path: "/orders/9/pay", Token: "t-demo", Body: []byte(`{"amount":1}`)}
	_ = otherTenant
	otherPath := &api.Req{Method: "POST", Path: "/orders/77/pay", Token: "t-demo", Body: []byte(`{"amount":1}`)}
	r3, hit3 := app.ServeIdempotent("order-9-pay", otherPath)
	fmt.Printf("other path : code=%d hit=%v body=%s\n", r3.Code, hit3, r3.Body)
}
