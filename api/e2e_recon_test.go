package api_test

import (
	"strings"
	"testing"
	"time"

	"gosvc/api"
	"gosvc/internal/ledger"
	"gosvc/internal/saga"
	"gosvc/internal/tx"
)

// oldApp 走现有 tx.Unit 路径：回滚补偿失败被吞，Rollback 恒返回 nil。
func oldApp(fault *ledger.Fault) (*api.App, *ledger.Ledger) {
	a, _ := api.New(api.DefaultOptions())
	lg := ledger.New(fault)
	lg.OpenAccount("acct", 1000)
	a.Router.Add("POST", "/v1/orders/:id/cancel", func(c *api.Ctx) {
		id := c.Req.Vars["id"]
		u := tx.New()
		// 正向：扣款 100；补偿：退款 100。每次补偿尝试恰好一次故障判定。
		u.Do(func() error { return lg.Debit("acct", 100, id) },
			func() error { return lg.Refund("acct", 100, id, fault != nil && fault.Fail()) })
		if err := u.Commit(); err != nil {
			c.Abort(500)
			return
		}
		// 外部触发取消回滚。Rollback 恒返回 nil，即使补偿全部失败。
		if err := u.Rollback(); err != nil {
			c.Abort(500)
			return
		}
		c.Resp.Body = []byte("cancelled")
	})
	return a, lg
}

// newApp 走 saga 补偿器：补偿后回查，失败强制上报并返回非成功码。
func newApp(fault *ledger.Fault, rechecks int, alert func(saga.Report)) (*api.App, *ledger.Ledger) {
	a, _ := api.New(api.DefaultOptions())
	lg := ledger.New(fault)
	lg.OpenAccount("acct", 1000)
	// 直接把外部上报通道交给 saga，失败由 saga 在 Report 上标记 Reported。
	comp := saga.New(saga.Config{Rechecks: rechecks, Interval: 200 * time.Millisecond, Alert: alert})
	a.Router.Add("POST", "/v2/orders/:id/cancel", func(c *api.Ctx) {
		id := c.Req.Vars["id"]
		if err := lg.Debit("acct", 100, id); err != nil {
			c.Abort(500)
			return
		}
		rep := comp.Refund(lg, "acct", 100, id, fault)
		if !rep.OK {
			c.Abort(500)
			c.Resp.Body = []byte("compensation failed and reported: " + rep.LastErr)
			return
		}
		c.Resp.Body = []byte("cancelled")
	})
	return a, lg
}

// TestE2EOldPathSuccessButLedgerMismatch 复现工单现象：
// 补偿失败后请求仍返回 200，但账面与流水对不上，且无任何上报。
func TestE2EOldPathSuccessButLedgerMismatch(t *testing.T) {
	app, lg := oldApp(ledger.NewFaultFirstK(99)) // 退款补偿永不成功

	resp := app.Serve(&api.Req{Method: "POST", Path: "/v1/orders/o1/cancel", Token: "t-demo"})

	if resp.Code != 200 {
		t.Fatalf("调用方拿到的应为成功码 200，实为 %d", resp.Code)
	}
	actual, expected, diff, entries := lg.Reconcile("acct")
	if diff == 0 {
		t.Fatal("补偿失败后账面与流水不应一致")
	}
	if entries != 2 {
		t.Fatalf("流水应有扣款、退款各一笔（共 2 笔），实为 %d", entries)
	}
	t.Logf("旧路径实测：HTTP=%d 账面=%d 流水推算=%d 差值=%d 流水笔数=%d",
		resp.Code, actual, expected, diff, entries)
	if diff != -100 {
		t.Fatalf("差值应为 -100（退款流水已记、账面未退），实为 %d", diff)
	}
}

// TestE2ENewPathOneRecheckHeals 证明加一次回查：
// 首次补偿失败、200ms 后回查重试成功，请求最终 200 且账实相符。
func TestE2ENewPathOneRecheckHeals(t *testing.T) {
	app, lg := newApp(ledger.NewFaultFirstK(1), 1, nil) // 只失败第一次

	resp := app.Serve(&api.Req{Method: "POST", Path: "/v2/orders/o2/cancel", Token: "t-demo"})

	if resp.Code != 200 {
		t.Fatalf("回查恢复后应为 200，实为 %d body=%s", resp.Code, resp.Body)
	}
	if _, _, diff, _ := lg.Reconcile("acct"); diff != 0 {
		t.Fatalf("回查成功后残差应为 0，实为 %d", diff)
	}
}

// TestE2ENewPathExhaustedReportsAndFails 证明回查用尽后：
// 不再返回假成功码（500），强制上报，残差如实暴露。
func TestE2ENewPathExhaustedReportsAndFails(t *testing.T) {
	var got saga.Report
	app, lg := newApp(ledger.NewFaultFirstK(99), 0, func(r saga.Report) { got = r })

	resp := app.Serve(&api.Req{Method: "POST", Path: "/v2/orders/o3/cancel", Token: "t-demo"})

	if resp.Code != 500 {
		t.Fatalf("补偿失败且无回查时应返回 500，实为 %d", resp.Code)
	}
	if !got.Reported || got.OK {
		t.Fatalf("失败必须上报：reported=%v ok=%v", got.Reported, got.OK)
	}
	if !strings.Contains(string(resp.Body), "reported") {
		t.Fatalf("响应体应表明失败已上报，实为 %s", resp.Body)
	}
	_, _, diff, entries := lg.Reconcile("acct")
	if diff != -100 || entries != 2 {
		t.Fatalf("残差应 -100、流水 2 笔，实为 diff=%d entries=%d", diff, entries)
	}
}
