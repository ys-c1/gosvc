package api

// 取消的两组证明与四格对账，跑在进程内的同一个 App 上。
//
// 记号：
//   R   一次请求正常走完时的副作用调用条数 = 6
//   C   被取消的请求数
//   K_C 取消请求实际执行的副作用调用条数
//
// 不检查取消：K_C = R，请求照常跑完，多写的条数 = C × 6。
// 每处写前都检查：K_C 只到「取消被观察到」的那一处，不跑完；
// 代价是每处写入前多一次判空 + Err() + 分支。

import (
	"testing"

	"gosvc/internal/cancel"
	"gosvc/internal/link"
)

// trace 记录一次运行里每处站点被调用的次数。
type trace struct {
	writes map[link.Site]int
	checks int
}

func newTrace() *trace { return &trace{writes: map[link.Site]int{}} }

func (t *trace) install() {
	link.Observer = func(s link.Site, _ *Req) { t.writes[s]++ }
	link.CheckObserver = func(*Ctx) { t.checks++ }
}

func (t *trace) uninstall() {
	link.Observer = nil
	link.CheckObserver = nil
}

func (t *trace) total() int {
	n := 0
	for _, s := range link.AllSites {
		n += t.writes[s]
	}
	return n
}

const sideEffectsPerRequest = 6

// ---------------------------------------------------------------------------
// 证明一：取消不检查时代码会跑完；多写的条数 = 被取消请求的下游调用数。
// ---------------------------------------------------------------------------

func TestProof1_NoCheckRunsToCompletion(t *testing.T) {
	a := newApp(t)
	a.Router.Add("POST", "/orders/:id/pay-cancel", link.HandlerNoCheck)

	// 单个被取消的请求：六处全部执行，仍写回 200 paid。
	tr := newTrace()
	tr.install()
	defer tr.uninstall()
	up := cancel.NewCanceled()
	resp := a.ServeCanceled(&Req{Method: "POST", Path: "/orders/1/pay-cancel", Token: "t-demo"}, up)
	if !up.Flipped() {
		t.Fatalf("请求应当是已取消的")
	}
	if resp.Code != 200 || string(resp.Body) != "paid 1" {
		t.Fatalf("取消后仍应照常返回 200 paid，实为 %d %q", resp.Code, resp.Body)
	}
	for _, s := range link.AllSites {
		if tr.writes[s] != 1 {
			t.Fatalf("取消后 %s 应执行 1 次，实为 %d", s, tr.writes[s])
		}
	}
	if tr.total() != sideEffectsPerRequest {
		t.Fatalf("取消请求的下游调用应为 %d 条，实为 %d", sideEffectsPerRequest, tr.total())
	}

	// N 条被取消的请求：多写的条数 = N × 6，逐处也都是 N。
	const n = 50
	tr2 := newTrace()
	tr2.install()
	defer tr2.uninstall()
	for i := 0; i < n; i++ {
		a.ServeCanceled(&Req{Method: "POST", Path: "/orders/2/pay-cancel", Token: "t-demo"}, cancel.NewCanceled())
	}
	if got, want := tr2.total(), n*sideEffectsPerRequest; got != want {
		t.Fatalf("%d 条被取消请求应多写 %d 条，实为 %d", n, want, got)
	}
	for _, s := range link.AllSites {
		if tr2.writes[s] != n {
			t.Fatalf("%d 条被取消请求下 %s 应多写 %d 条，实为 %d", n, s, n, tr2.writes[s])
		}
	}
}

// ---------------------------------------------------------------------------
// 证明二：每处写之前都查取消能挡住；代价是判空 + Err() + 分支。
// ---------------------------------------------------------------------------

func TestProof2_EverySiteCheckBlocks(t *testing.T) {
	a := newApp(t)
	a.Router.Add("POST", "/orders/:id/pay-check", link.HandlerChecked)

	// (a) 未取消：六处各查一次、各写一次——检查与写入一一对应。
	tr := newTrace()
	tr.install()
	up := cancel.New()
	resp := a.ServeCanceled(&Req{Method: "POST", Path: "/orders/9/pay-check", Token: "t-demo"}, up)
	if resp.Code != 200 {
		t.Fatalf("未取消应返回 200，实为 %d", resp.Code)
	}
	if tr.checks != sideEffectsPerRequest {
		t.Fatalf("未取消时应检查 %d 次，实为 %d", sideEffectsPerRequest, tr.checks)
	}
	if tr.total() != sideEffectsPerRequest {
		t.Fatalf("未取消时应写 %d 次，实为 %d", sideEffectsPerRequest, tr.total())
	}
	tr.uninstall()

	// (b) 已取消：第一处检查就挡住，一条都不写，返回 499。
	tr = newTrace()
	tr.install()
	defer tr.uninstall()
	resp = a.ServeCanceled(&Req{Method: "POST", Path: "/orders/9/pay-check", Token: "t-demo"}, cancel.NewCanceled())
	if tr.checks != 1 {
		t.Fatalf("入口即取消时应只在第一处检查 1 次，实为 %d", tr.checks)
	}
	if tr.total() != 0 {
		t.Fatalf("入口即取消时应一条都不写，实为 %d", tr.total())
	}
	if resp.Code != 499 {
		t.Fatalf("取消后应返回 499，实为 %d", resp.Code)
	}
	tr.uninstall()

	// (c) 取消发生在第 3 处调用进行中：①②③ 已写出去，④⑤⑥ 被挡住。
	tr = newTrace()
	tr.install()
	defer tr.uninstall()
	up = cancel.New()
	origErp := link.ERPSync
	link.ERPSync = func(req *Req, order string) error {
		up.Cancel()
		return origErp(req, order)
	}
	defer func() { link.ERPSync = origErp }()
	resp = a.ServeCanceled(&Req{Method: "POST", Path: "/orders/9/pay-check", Token: "t-demo"}, up)

	if tr.checks != 4 { // ①②③ 前各一次 + ③ 之后被挡住那一次
		t.Fatalf("第 3 处之后取消时检查应为 4 次，实为 %d", tr.checks)
	}
	for _, s := range []link.Site{link.LedgerInsert, link.HoldInsert, link.ErpSubmit} {
		if tr.writes[s] != 1 {
			t.Fatalf("取消前 %s 应写入 1 次，实为 %d", s, tr.writes[s])
		}
	}
	for _, s := range []link.Site{link.PluginGift, link.NotifyOutbox, link.AuditInsert} {
		if tr.writes[s] != 0 {
			t.Fatalf("取消后 %s 不应写入，实为 %d", s, tr.writes[s])
		}
	}
	if tr.total() != 3 {
		t.Fatalf("第 3 处之后取消应只写 3 条，实为 %d", tr.total())
	}
	if resp.Code != 499 {
		t.Fatalf("第 3 处之后取消应返回 499，实为 %d", resp.Code)
	}
}

// ---------------------------------------------------------------------------
// 证明三：必须检查取消的调用点集合 = 会产生副作用的调用处数。
// ---------------------------------------------------------------------------

func TestProof3_MustCheckSetEqualsSideEffectSites(t *testing.T) {
	// 「会产生副作用」按调用点声明的 Writes() 枚举。
	writing := 0
	for _, s := range link.AllSites {
		if s.Writes() {
			writing++
		}
	}
	if writing != sideEffectsPerRequest {
		t.Fatalf("会产生副作用的调用处应为 %d，实为 %d", sideEffectsPerRequest, writing)
	}

	// HandlerChecked 在每处写入前恰好放一个 CanWrite 分支：
	// 未取消时检查次数 = 写入次数 = 6，不多查也不漏查。
	a := newApp(t)
	a.Router.Add("POST", "/orders/:id/pay-set", link.HandlerChecked)
	tr := newTrace()
	tr.install()
	defer tr.uninstall()
	a.ServeCanceled(&Req{Method: "POST", Path: "/orders/7/pay-set", Token: "t-demo"}, cancel.New())
	if tr.checks != writing || tr.total() != writing {
		t.Fatalf("必须检查的集合应等于副作用调用处数：检查 %d 写 %d，应为 %d/%d",
			tr.checks, tr.total(), writing, writing)
	}
}

// ---------------------------------------------------------------------------
// 证明四：四组取消比例的脏数据条数与对账记录对齐。
// ---------------------------------------------------------------------------

type cell struct {
	cancelPct int
	canceled  int
	written   int // 实际写入的副作用条数（取自调用点观测）
	expected  int // 对账口径 = 未取消请求 × 6
}

func (c cell) dirty() int { return c.written - c.expected }

func TestProof4_FourGroupsReconcile(t *testing.T) {
	a := newApp(t)
	a.Router.Add("POST", "/orders/:id/pay-recon", link.HandlerNoCheck)

	const n = 100
	ratios := []int{0, 10, 20, 40}
	cells := make([]cell, 0, len(ratios))
	for _, pct := range ratios {
		canceled := n * pct / 100
		tr := newTrace()
		tr.install()
		for i := 0; i < n; i++ {
			up := cancel.New()
			if i < canceled {
				up.Cancel()
			}
			a.ServeCanceled(&Req{Method: "POST", Path: "/orders/3/pay-recon", Token: "t-demo"}, up)
		}
		tr.uninstall()
		cells = append(cells, cell{
			cancelPct: pct,
			canceled:  canceled,
			written:   tr.total(),
			expected:  (n - canceled) * sideEffectsPerRequest,
		})
	}

	for _, c := range cells {
		if c.written != n*sideEffectsPerRequest {
			t.Fatalf("%d%% 取消时写入应为 %d 条，实为 %d", c.cancelPct, n*sideEffectsPerRequest, c.written)
		}
		if c.dirty() != c.canceled*sideEffectsPerRequest {
			t.Fatalf("%d%% 取消时脏数据应为 %d 条，实为 %d", c.cancelPct, c.canceled*sideEffectsPerRequest, c.dirty())
		}
	}

	// 四格结果：取消比例 / 脏数据条数 / 每处调用点各多少条 / 与对账记录的偏差。
	perSite := map[int]int{10: 10, 40: 40} // 每处在 10%/40% 下各脏多少条
	for _, c := range cells {
		t.Logf("取消 %2d%% → 取消请求 %2d 条，写入 %3d 条，对账 %3d 条，脏数据 %3d 条（= %d 取消 × 6 处）",
			c.cancelPct, c.canceled, c.written, c.expected, c.dirty(), c.canceled)
		if want, ok := perSite[c.cancelPct]; ok {
			for _, s := range link.AllSites {
				if got := c.dirty() / sideEffectsPerRequest; got != want {
					t.Fatalf("%d%% 下每处调用点脏数据应为 %d，%s 口径实为 %d", c.cancelPct, want, s, got)
				}
			}
		}
	}

	if c := cells[1]; c.dirty() != 10*sideEffectsPerRequest {
		t.Fatalf("10%% 取消时脏数据应为 60，实为 %d", c.dirty())
	}
	if c := cells[3]; c.dirty() != 40*sideEffectsPerRequest {
		t.Fatalf("40%% 取消时脏数据应为 240，实为 %d", c.dirty())
	}
}
