package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"gosvc/api"
	"gosvc/internal/audit"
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

	runAuditDemo(app)
}

// runAuditDemo 端到端演示分级保留：写入 -> 清扫（热转冷/到期归档）->
// 只读时间范围检索 -> 按需导出归档校验。数据落在 build/audit（.gitignore 已忽略 build/）。
func runAuditDemo(app *api.App) {
	const root = "build/audit"
	hot := audit.NewStore()
	cold, err := audit.NewColdStore(root + "/cold")
	if err != nil {
		fmt.Fprintln(os.Stderr, "audit cold init failed:", err)
		return
	}
	arch, err := audit.NewArchive(root + "/archive")
	if err != nil {
		fmt.Fprintln(os.Stderr, "audit archive init failed:", err)
		return
	}

	// 推荐策略：安全/资金保留 36 个月、普通操作 6 个月，到期前 7 天导出归档。
	policy := audit.ComplianceTieredPolicy()
	mgr, err := audit.NewManager(policy, hot, cold, arch, audit.RealClock{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "audit manager init failed:", err)
		return
	}
	qs := audit.NewQueryService(hot, cold)
	app.RegisterAuditRoutes(qs)

	now := time.Now().UTC()
	hot.Append(audit.NewRecord(audit.KindSecurity, audit.Event{
		Actor: "alice", Action: "login", Target: "svc",
		Extra: map[string]string{"ip": "13800138000"},
	}, now.Add(-2*time.Hour)))
	hot.Append(audit.NewRecord(audit.KindFinancial, audit.Event{
		Actor: "bob", Action: "pay", Target: "order-1001",
		Extra: map[string]string{"amount": "99.50"},
	}, now.Add(-10*24*time.Hour)))
	// 100 天前的普通操作日志：超过 90 天热存窗口，本轮清扫迁入冷段。
	hot.Append(audit.NewRecord(audit.KindOperation, audit.Event{
		Actor: "carol", Action: "view", Target: "doc-7",
	}, now.Add(-100*24*time.Hour)))
	// 400 天前的安全记录：已在冷存可查窗口（36 个月）内。
	hot.Append(audit.NewRecord(audit.KindSecurity, audit.Event{
		Actor: "admin", Action: "perm.change", Target: "role-3",
	}, now.Add(-400*24*time.Hour)))

	st, err := mgr.RunOnce()
	if err != nil {
		fmt.Fprintln(os.Stderr, "audit sweep failed:", err)
	} else {
		fmt.Printf("audit sweep: migrated=%d exported=%d purged=%d bundles=%v warnings=%v\n",
			st.Migrated, st.Exported, st.Purged, st.Bundles, st.Warnings)
	}

	// 合规时间范围检索：近 800 天、安全+资金类，走只读查询服务（HTTP 入口）。
	qpath := "/audit/events?from=" + now.Add(-800*24*time.Hour).Format("2006-01-02") +
		"&to=" + now.Add(24*time.Hour).Format("2006-01-02") +
		"&kind=security,financial&limit=20"
	resp := app.Serve(&api.Req{Method: "GET", Path: qpath, Token: "t-demo"})
	body := string(resp.Body)
	if len(body) > 400 {
		body = body[:400] + "..."
	}
	fmt.Printf("audit query: code=%d body=%s\n", resp.Code, body)

	// 合规工单按需导出最近 30 天并校验归档包。
	bundle, err := mgr.ExportRange(context.Background(), now.Add(-30*24*time.Hour), now,
		[]audit.Kind{audit.KindSecurity, audit.KindFinancial}, "demo-compliance")
	if err != nil {
		fmt.Fprintln(os.Stderr, "audit export failed:", err)
		return
	}
	n, err := arch.Verify(bundle.ID)
	fmt.Printf("audit export: bundle=%s count=%d verify=%d err=%v\n", bundle.ID, bundle.Count, n, err)
}
