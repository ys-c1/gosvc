package main

import (
	"fmt"
	"os"
	"path/filepath"

	"gosvc/api"
	"gosvc/internal/health"
	"gosvc/internal/resume"
)

func main() {
	cmd := "demo"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "demo":
		demo()
	case "sim":
		sim()
	default:
		fmt.Fprintln(os.Stderr, "usage: gosvc [demo|sim]")
		os.Exit(2)
	}
}

func demo() {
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

// sim 模拟一小时批量任务在中途崩溃后续跑，对四组落地标记粒度
// （外加 g=0 不落地对照组）统计重复处理行数，并逐条核对任务日志。
func sim() {
	const (
		rate     = 100    // 行/秒
		duration = 3600   // 任务时长：一小时
		crash    = 223217 // 崩溃时已处理行数（第 2232.17 秒，约 37 分 12 秒）
		fsyncMs  = 1.0    // 每次落地标记的持久化成本，毫秒（建模值）
	)
	dir := filepath.Join("artifacts", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mkdir:", err)
		os.Exit(1)
	}

	// 四组粒度：1、100、1000、10000 行；g=0 为进度只在内存的对照组。
	granularities := []int64{0, 1, 100, 1000, 10000}
	fmt.Printf("task: 1h @ %d lines/s, N=%d, crash at line %d (t=%.2fs)\n\n",
		rate, rate*duration, crash, float64(crash)/rate)
	fmt.Printf("%-6s %-10s %-10s %-10s %-10s %-12s %-10s\n",
		"g", "resume", "dup(sim)", "dup(log)", "mismatch", "ckptWrites", "fsyncCost")

	type row struct {
		g   int64
		st  resume.Stats
		dup int64
	}
	var rows []row
	for _, g := range granularities {
		p := resume.Params{Rate: rate, DurationSec: duration, Granularity: g, CrashLine: crash}
		path := filepath.Join(dir, fmt.Sprintf("task_g%d.log", g))
		f, err := os.Create(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, "create:", err)
			os.Exit(1)
		}
		st := resume.Simulate(f, p)
		f.Close()

		rf, err := os.Open(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, "open:", err)
			os.Exit(1)
		}
		vs, err := resume.Verify(rf)
		rf.Close()
		if err != nil {
			fmt.Fprintln(os.Stderr, "verify:", err)
			os.Exit(1)
		}
		mismatch := st.Duplicates - vs.Duplicates
		if mismatch < 0 {
			mismatch = -mismatch
		}
		fmt.Printf("%-6d %-10d %-10d %-10d %-10d %-12d %.1fs\n",
			g, st.ResumeFrom, st.Duplicates, vs.Duplicates, mismatch,
			st.CheckpointWrites, float64(st.CheckpointWrites)*fsyncMs/1000)
		rows = append(rows, row{g, st, vs.Duplicates})
	}

	// 重复超十条的粒度：逐条写出粒度、条数、占比与对理论期望的偏差。
	fmt.Println("\nduplicates > 10 (detail):")
	n := float64(rate * duration)
	for _, r := range rows {
		if r.dup <= 10 {
			continue
		}
		share := float64(r.dup) / n * 100
		if r.g == 0 {
			fmt.Printf("  g=memory-only  dup=%d  share=%.4f%%  (no persisted marker: full reprocess of run 1)\n",
				r.dup, share)
			continue
		}
		exp := float64(r.g-1) / 2 // 崩溃点均匀分布时的期望重复条数
		dev := (float64(r.dup) - exp) / exp * 100
		fmt.Printf("  g=%-6d dup=%-6d share=%.4f%%  expect=%.1f bound=%d dev=%+.1f%%\n",
			r.g, r.dup, share, exp, r.g-1, dev)
	}
}
