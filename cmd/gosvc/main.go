package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"gosvc/api"
	"gosvc/internal/health"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gosvc demo")
		os.Exit(2)
	}

	// 可控的数据库依赖：dbDown 切换模拟「数据库断了」。
	dbDown := false
	app, err := api.New(api.Options{
		RatePerSec:     10,
		IdemTTL:        60,
		Tokens:         map[string]string{"t-demo": "acme"},
		ReadyTimeoutMS: 2000, // 依赖超时 T=2s，与核对场景一致
		ReadyChecks: map[string]health.Check{
			"db": func() error {
				if dbDown {
					return errors.New("dial tcp 10.0.0.5:5432: connect: connection refused")
				}
				return nil
			},
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "init failed:", err)
		os.Exit(1)
	}
	app.Router.Add("POST", "/orders/:id/pay", func(c *api.Ctx) {
		c.Set("order", c.Req.Vars["id"])
		c.Resp.Body = []byte("paid " + c.Req.Vars["id"])
	})

	req := &api.Req{Method: "POST", Path: "/orders/42/pay", Token: "t-demo"}
	r1, hit1 := app.ServeIdempotent("key-42", req)
	r2, hit2 := app.ServeIdempotent("key-42", req)
	fmt.Printf("first=%d hit=%v body=%s\n", r1.Code, hit1, r1.Body)
	fmt.Printf("second=%d hit=%v body=%s\n", r2.Code, hit2, r2.Body)

	bad := &api.Req{Method: "POST", Path: "/orders/42/pay", Token: "nope"}
	fmt.Printf("unauth=%d\n", app.Serve(bad).Code)

	// 探针分离演示：依赖正常时 /livez 与 /readyz 都 200。
	liveOK := app.Serve(&api.Req{Method: "GET", Path: "/livez"})
	readyOK := app.Serve(&api.Req{Method: "GET", Path: "/readyz"})
	fmt.Printf("probe deps-ok:      /livez=%d %s | /readyz=%d %s\n",
		liveOK.Code, liveOK.Body, readyOK.Code, readyOK.Body)

	// 数据库断开：存活探针打到本进程仍 200（只证明进程活着），
	// 就绪探针跑同一套依赖检查，返回 503 并带 db 失败明细。
	dbDown = true
	liveDown := app.Serve(&api.Req{Method: "GET", Path: "/livez"})
	readyDown := app.Serve(&api.Req{Method: "GET", Path: "/readyz"})
	fmt.Printf("probe db-down:      /livez=%d %s (liveness 不查依赖，照旧存活)\n",
		liveDown.Code, liveDown.Body)
	fmt.Printf("probe db-down:      /readyz=%d %s (readiness 摘流依据)\n",
		readyDown.Code, readyDown.Body)

	// 比例区间（T=2s）：P=5s -> [0.40,0.50]；P=30s -> [0.067,0.133]。
	for _, p := range []struct {
		name string
		p    time.Duration
	}{{"P=5s", 5_000_000_000}, {"P=30s", 30_000_000_000}} {
		rho, lo, hi := health.AllowedBand(health.ProbePolicy{
			Period: p.p, Timeout: 2_000_000_000, FailureThreshold: 2,
		})
		fmt.Printf("band %s T=2s: rho=T/P=%.4f 允许同时不健康区间=[%.3f, %.3f]\n", p.name, rho, lo, hi)
	}
	fmt.Printf("idem=%d\n", app.Idem.Len())
}
