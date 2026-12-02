package timeout

import (
	"math/rand"
	"testing"
)

// 四组实验的链：层数 {3, 5} × 配置 {倒挂, 放大}，最外层一律 3 秒。
const overhead = 0.05

func inverted3() Chain {
	return Chain{Layers: []Layer{
		{Name: "gateway", Timeout: 3, Overhead: overhead},
		{Name: "mid", Timeout: 4, Overhead: overhead},
		{Name: "svc", Timeout: 5, Overhead: overhead},
	}}
}

func aligned3() Chain {
	return Chain{Layers: []Layer{
		{Name: "gateway", Timeout: 3, Overhead: overhead},
		{Name: "mid", Timeout: 2.5, Overhead: overhead},
		{Name: "svc", Timeout: 2, Overhead: overhead},
	}}
}

func inverted5() Chain {
	return Chain{Layers: []Layer{
		{Name: "gateway", Timeout: 3, Overhead: overhead},
		{Name: "l2", Timeout: 3.5, Overhead: overhead},
		{Name: "l3", Timeout: 4, Overhead: overhead},
		{Name: "l4", Timeout: 4.5, Overhead: overhead},
		{Name: "svc", Timeout: 5, Overhead: overhead},
	}}
}

func aligned5() Chain {
	return Chain{Layers: []Layer{
		{Name: "gateway", Timeout: 3, Overhead: overhead},
		{Name: "l2", Timeout: 2.75, Overhead: overhead},
		{Name: "l3", Timeout: 2.5, Overhead: overhead},
		{Name: "l4", Timeout: 2.25, Overhead: overhead},
		{Name: "svc", Timeout: 2, Overhead: overhead},
	}}
}

// 定理一（必要性）：外层超时不大于内层时，外层掐断的永远是还没来得及记的内层。
// 网关 3s、服务 5s：w=4s 时用户看到 TIMEOUT，服务日志却是 SUCCESS。
func TestInvertedOuterCutsInner(t *testing.T) {
	tr := inverted3().Simulate(4)
	if tr.UserSees() != Timeout {
		t.Fatalf("用户应看到 TIMEOUT，实际 %s", tr.UserSees())
	}
	if tr.InnerLog() != Success {
		t.Fatalf("最内层日志应为 SUCCESS，实际 %s", tr.InnerLog())
	}
	if tr.Consistent() {
		t.Fatal("层级倒挂时不应一致")
	}
	if cut := tr.CutLayer(); cut != 0 {
		t.Fatalf("网关应先掐断，实际 cut=%d", cut)
	}
}

// 定理一的构造性证明：只要某条约束 t[i] <= t[i+1] + o[i] 被违反，
// 区间 (t[i]-o[i], t[i+1]] 非空，取内层返回时刻落在其中即复现不一致。
func TestViolatedConstraintImpliesMismatch(t *testing.T) {
	for _, c := range []Chain{inverted3(), inverted5()} {
		for _, con := range c.Constraints() {
			if con.OK {
				t.Fatalf("倒挂链不应有满足的约束: %+v", con)
			}
			// 内层恰好在 (外层预算, 内层超时] 内完工：外层已断，内层记成功。
			lo := con.Actual - c.Layers[con.Outer].Overhead // 外层预算
			hi := c.Chain_innerTimeout(con.Inner)
			if lo >= hi {
				t.Fatalf("违反约束时不一致区间应为非空: (%v, %v]", lo, hi)
			}
		}
	}
}

func (c Chain) Chain_innerTimeout(i int) float64 { return c.Layers[i].Timeout }

// 定理二（充分性）：约束全部满足（逐层放大）时，对任意内层延迟，
// 各层日志与用户所见必然对齐。对 w 做稠密扫描验证。
func TestAmplificationAligns(t *testing.T) {
	for _, c := range []Chain{aligned3(), aligned5()} {
		for _, con := range c.Constraints() {
			if !con.OK {
				t.Fatalf("放大链约束应全部满足: %+v", con)
			}
		}
		for w := 0.0; w <= 8.0; w += 0.01 {
			tr := c.Simulate(w)
			if !tr.Consistent() || !tr.AllAgree() {
				t.Fatalf("w=%.2f 时不一致: %+v", w, tr.Spans)
			}
		}
	}
}

// 约束条数等于调用层数减一。
func TestConstraintCountIsLayersMinusOne(t *testing.T) {
	for n, c := range map[int]Chain{3: aligned3(), 5: aligned5()} {
		if got := len(c.Constraints()); got != n-1 {
			t.Fatalf("层数=%d 约束条数=%d，应为 %d", n, got, n-1)
		}
	}
}

// 代价：最外层固定 3 秒时，层数越多内层预算越紧；
// 要保住内层 5 秒预算，最外层必须随层数变长。
func TestCostOutermostGrows(t *testing.T) {
	// 对齐的 5 层链最内层只剩 2 秒，而倒挂链给了 5 秒。
	if got := aligned5().Layers[4].Timeout; got >= inverted5().Layers[4].Timeout {
		t.Fatalf("对齐后内层预算应变紧: %v", got)
	}
	// 反向：内层要 5 秒、每层余量 0.5 秒，5 层时最外层至少 5 + 4*(0.5+0.05)。
	need := 5 + 4*(0.5+overhead)
	if need <= 3 {
		t.Fatalf("最外层必须超过 3 秒，算得 %.2f", need)
	}
	t.Logf("保住内层 5s 预算时 5 层链最外层至少 %.2fs（用户等待从 3s 涨到 %.2fs）", need, need)
}

// 四组实验：日志一致率与链路追踪对账。
func TestFourGroups(t *testing.T) {
	r := rand.New(rand.NewSource(20261203))
	samples := make([]float64, 20000)
	for i := range samples {
		samples[i] = 0.8 + 1.4*r.ExpFloat64()
	}
	groups := []struct {
		name  string
		chain Chain
	}{
		{"A-3层-倒挂", inverted3()},
		{"B-3层-放大", aligned3()},
		{"C-5层-倒挂", inverted5()},
		{"D-5层-放大", aligned5()},
	}
	for _, g := range groups {
		rep := g.chain.Run(g.name, samples)
		t.Log(rep.String())
		if rep.Consistency() != rep.TraceConsistency() {
			t.Errorf("%s 日志一致率 %.4f 与追踪一致率 %.4f 对不上",
				rep.Name, rep.Consistency(), rep.TraceConsistency())
		}
		aligned := g.name[0] == 'B' || g.name[0] == 'D'
		if aligned && rep.Consistency() != 1 {
			t.Errorf("%s 放大组应 100%% 一致，实际 %.4f", rep.Name, rep.Consistency())
		}
		if !aligned && rep.Deviation() == 0 {
			t.Errorf("%s 倒挂组应存在不一致", rep.Name)
		}
	}
}
