package main

import (
	"fmt"
	"os"

	"io"

	"gosvc/api"
	"gosvc/internal/health"
	"gosvc/internal/obs"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gosvc demo | clockreport")
		os.Exit(2)
	}
	if os.Args[1] == "clockreport" {
		writeClockReport(os.Stdout)
		return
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

// writeClockReport 输出跨机时钟比对：事故复现、四组漂移量、统一时钟源
// 的收益与代价，以及必须取同一时钟源的日志点集合。
func writeClockReport(w io.Writer) {
	obs.WriteIncidentReport(w, obs.ReplicateIncident())
	baseline, groups, corrected := obs.AnalyzeAll()
	obs.WriteReport(w, baseline, groups, corrected)
	healthy, freeRun, partial := obs.SourceTimeline()
	obs.WriteSourceReport(w, healthy, freeRun, partial)

	cross := obs.CrossMachineFields()
	fmt.Fprintf(w, "\n== 必须同源的日志点集合：%d 个跨机可见时间字段 ==\n", len(cross))
	for _, p := range cross {
		fmt.Fprintf(w, "  %-14s %-6s 与 %-14s 比较（%s）\n", p.Field, p.Machine, p.CompareWith, p.Note)
	}
	fmt.Fprintln(w, "其余本机字段取单调时钟，不进入该集合。")
}
