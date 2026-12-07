package api

import (
	"encoding/json"
	"testing"
	"time"

	"gosvc/internal/audit"
)

func newAuditApp(t *testing.T) (*App, *audit.Store) {
	t.Helper()
	a, err := New(DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	hot := audit.NewStore()
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	hot.Append(audit.Record{Time: base.Add(-2 * time.Hour), Kind: audit.KindSecurity,
		Actor: "alice", Action: "login", Target: "svc"})
	hot.Append(audit.Record{Time: base.Add(-20 * 24 * time.Hour), Kind: audit.KindFinancial,
		Actor: "bob", Action: "pay", Target: "o-9"})
	hot.Append(audit.Record{Time: base.Add(-200 * 24 * time.Hour), Kind: audit.KindOperation,
		Actor: "carol", Action: "view", Target: "doc"})
	a.RegisterAuditRoutes(audit.NewQueryService(hot))
	return a, hot
}

func TestAuditEventsRouteTimeRangeAndKind(t *testing.T) {
	a, _ := newAuditApp(t)

	// query string 必须能被路由正确匹配（Serve 剥离 ? 后再 Match）。
	req := &Req{
		Method: "GET",
		Path:   "/audit/events?from=2026-05-01&to=2026-06-02&kind=security,financial&limit=10",
		Token:  "t-demo",
	}
	resp := a.Serve(req)
	if resp.Code != 200 {
		t.Fatalf("应 200，got %d body=%s", resp.Code, resp.Body)
	}
	var page audit.Page
	if err := json.Unmarshal(resp.Body, &page); err != nil {
		t.Fatalf("响应不是合法 Page JSON: %v body=%s", err, resp.Body)
	}
	if len(page.Items) != 2 {
		t.Fatalf("时间范围+类型过滤应命中 2 条，got %d (%+v)", len(page.Items), page.Items)
	}
	// 倒序：最近的 security login 在前。
	if page.Items[0].Action != "login" {
		t.Fatalf("首条应为 login，got %s", page.Items[0].Action)
	}
}

func TestAuditEventsDateOnlyToIncludesEndOfDay(t *testing.T) {
	a, _ := newAuditApp(t)
	// to=2026-05-12：financial 记录在 base(6/1) 前 20 天 = 5/12 12:00，
	// date-only 的 to 取当天 23:59:59，应命中。
	req := &Req{Method: "GET", Path: "/audit/events?to=2026-05-12&kind=financial", Token: "t-demo"}
	resp := a.Serve(req)
	if resp.Code != 200 {
		t.Fatalf("应 200，got %d", resp.Code)
	}
	var page audit.Page
	if err := json.Unmarshal(resp.Body, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Action != "pay" {
		t.Fatalf("date-only to 应含当天记录，got %+v", page.Items)
	}
}

func TestAuditEventsBadTimeAndLimit(t *testing.T) {
	a, _ := newAuditApp(t)
	for _, p := range []string{
		"/audit/events?from=not-a-date",
		"/audit/events?limit=0",
		"/audit/events?limit=abc",
	} {
		resp := a.Serve(&Req{Method: "GET", Path: p, Token: "t-demo"})
		if resp.Code != 400 {
			t.Fatalf("%s 应 400，got %d body=%s", p, resp.Code, resp.Body)
		}
	}
}

func TestAuditEventsRequiresAuth(t *testing.T) {
	a, _ := newAuditApp(t)
	resp := a.Serve(&Req{Method: "GET", Path: "/audit/events", Token: "wrong"})
	if resp.Code != 401 {
		t.Fatalf("无有效 token 应 401，got %d", resp.Code)
	}
}
