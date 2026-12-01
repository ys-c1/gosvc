package budget

import (
	"testing"
	"time"
)

func ms(n int64) time.Duration { return time.Duration(n) * time.Millisecond }

// 题设固定参数：三层、接口上限 800ms、开销预留 25ms、各层下限 [50,50,200]。
const capB = 800

var (
	floors = []time.Duration{ms(50), ms(50), ms(200)}
	capA   = ms(775) // B - δ(25ms)
	// 四组分配方案（毫秒）。
	schemes = []Scheme{
		{Name: "S1-full-cap-per-layer", Note: "每层都按接口上限满配 800", Shares: []time.Duration{ms(800), ms(800), ms(800)}},
		{Name: "S2-equal-300", Note: "三层均分 300，合计 900 > 800", Shares: []time.Duration{ms(300), ms(300), ms(300)}},
		{Name: "S3-equal-250", Note: "区间内均分 250，合计 750", Shares: []time.Duration{ms(250), ms(250), ms(250)}},
		{Name: "S4-weighted", Note: "按层成本加权 [150,200,400]，合计 750", Shares: []time.Duration{ms(150), ms(200), ms(400)}},
	}
)

// TestNaiveSumIsStackedBound：朴素模型下总预算就是各层超时之和；
// S1 三层各 800 的最坏路径总时长 = 2400ms = 3 倍单层上限。
func TestNaiveSumIsStackedBound(t *testing.T) {
	got := schemes[0].Sum()
	if want := ms(2400); got != want {
		t.Fatalf("S1 朴素总预算应为 %v，实为 %v", want, got)
	}
	// 确定性最坏路径：每层工作 900ms（超过任何一层份额），朴素模式逐层吃满超时。
	work := []time.Duration{ms(900), ms(900), ms(900)}
	m := ModelChain(schemes[0].Shares, work, NaiveIndependent, ms(capB))
	if m.Total != ms(2400) {
		t.Fatalf("朴素最坏链总时长应为 2400ms，实为 %v（各层占用 %v）", m.Total, m.Occupied)
	}
	for i, to := range m.TimedOut {
		if !to {
			t.Fatalf("第 %d 层应超时", i+1)
		}
	}
}

// TestPropagatedCapsTotalAtB：同一最坏输入下，剩余预算传播把总时长钳在 B=800。
// 份额和 > B 的方案被共享截止钳到贴近 B；份额和 ≤ B 的方案则被份额和钳住。
func TestPropagatedCapsTotalAtB(t *testing.T) {
	work := []time.Duration{ms(900), ms(900), ms(900)}
	for _, s := range schemes {
		m := ModelChain(s.Shares, work, PropagatedRemaining, ms(capB))
		if m.Total > ms(capB) {
			t.Fatalf("%s 传播后总时长 %v 超过上限 %v", s.Name, m.Total, ms(capB))
		}
		if s.Sum() > ms(capB) {
			if m.Total < ms(capB)-time.Millisecond {
				t.Fatalf("%s 份额和 %v > B，全慢路径应被钳到贴近 800，实为 %v", s.Name, s.Sum(), m.Total)
			}
		} else if m.Total != s.Sum() {
			t.Fatalf("%s 份额和 %v ≤ B，全慢路径应吃满份额和，实为 %v", s.Name, s.Sum(), m.Total)
		}
	}
}

// TestPropagatedWithinShareSum：份额和 ≤ B 时，传播模式逐层给满份额，
// 总时长 = Σa_i（不触发全局钳制），且 ≤ B。
func TestPropagatedWithinShareSum(t *testing.T) {
	// 每层工作都超过自己的份额，逼迫每层吃满授予超时。
	work := []time.Duration{ms(400), ms(400), ms(400)}
	for _, idx := range []int{2, 3} { // S3、S4
		s := schemes[idx]
		m := ModelChain(s.Shares, work, PropagatedRemaining, ms(capB))
		if m.Total != s.Sum() {
			t.Fatalf("%s 应吃到份额和 %v，实为 %v（grants=%v）", s.Name, s.Sum(), m.Total, m.Granted)
		}
		if m.Total > ms(capB) {
			t.Fatalf("%s 份额和 %v 不应超过 B=800", s.Name, s.Sum())
		}
		if m.BudgetHit {
			t.Fatalf("%s 份额和 ≤ B，不应被剩余预算钳制", s.Name)
		}
	}
}

// TestPropagatedClampsOverBudgetSchemes：份额和 > B 的方案会在某层被
// 剩余预算钳制（后层饥饿），但总时长仍不超过 B。
func TestPropagatedClampsOverBudgetSchemes(t *testing.T) {
	work := []time.Duration{ms(900), ms(900), ms(900)}
	for _, idx := range []int{0, 1} { // S1、S2
		s := schemes[idx]
		m := ModelChain(s.Shares, work, PropagatedRemaining, ms(capB))
		if !m.BudgetHit {
			t.Fatalf("%s 份额和 %v > B，应触发预算钳制", s.Name, s.Sum())
		}
		if m.Total > ms(capB) {
			t.Fatalf("%s 传播后仍超限：%v", s.Name, m.Total)
		}
	}
}

// TestRemainingDerivation：直接验证 LayerTimeout = min(share, remaining)
// 且归纳不变量 E_i ≤ B 对任意逐层占用成立。
func TestRemainingDerivation(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewAt(ms(800), now)
	// 进入第一层时剩余 800；份额 300 → grant 300。
	if g := b.LayerTimeout(ms(300), now); g != ms(300) {
		t.Fatalf("首层 grant 应为 300，实为 %v", g)
	}
	// 假设第一层实际花了 350（超过份额的异常情况由守卫截断在 grant），
	// 进入第二层时虚拟 now = start+350，剩余 450；份额 300 → grant 300。
	now2 := now.Add(ms(350))
	if r := b.Remaining(now2); r != ms(450) {
		t.Fatalf("剩余应为 450，实为 %v", r)
	}
	if g := b.LayerTimeout(ms(300), now2); g != ms(300) {
		t.Fatalf("二层 grant 应为 min(300,450)=300，实为 %v", g)
	}
	// 若已过 600，剩余 200；份额 300 → grant 200（由前层剩余推出）。
	now3 := now.Add(ms(600))
	if g := b.LayerTimeout(ms(300), now3); g != ms(200) {
		t.Fatalf("三层 grant 应为 min(300,200)=200，实为 %v", g)
	}
}

// TestIntervalBounds：数值化核对题设区间。
func TestIntervalBounds(t *testing.T) {
	want := map[int][2]int64{
		0: {50, 525},  // a1 ∈ [50, 775-50-200]
		1: {50, 525},  // a2 ∈ [50, 775-50-200]
		2: {200, 675}, // a3 ∈ [200, 775-50-50]
	}
	for i, w := range want {
		lo, hi, ok := Interval(i, floors, capA)
		if !ok {
			t.Fatalf("第 %d 层区间应可行", i+1)
		}
		if lo.Milliseconds() != w[0] || hi.Milliseconds() != w[1] {
			t.Fatalf("第 %d 层区间应为 [%d,%d]，实为 [%d,%d]", i+1, w[0], w[1], lo.Milliseconds(), hi.Milliseconds())
		}
	}
}

// TestSchemeFeasibility：四方案在耦合可行域中的落位。
func TestSchemeFeasibility(t *testing.T) {
	want := []bool{false, false, true, true} // S1 越界；S2 联合约束违约；S3/S4 在域内
	for i, s := range schemes {
		got := Feasible(s.Shares, floors, capA)
		if got != want[i] {
			t.Fatalf("%s 可行性应为 %v，实为 %v（sum=%v）", s.Name, want[i], got, s.Sum())
		}
	}
	// S2 的每一层单独看都在自己的区间内——证明区间是耦合的。
	for i, a := range schemes[1].Shares {
		lo, hi, ok := Interval(i, floors, capA)
		if !ok || a < lo || a > hi {
			t.Fatalf("S2 第 %d 层 a=%v 应单独落在区间 [%v,%v] 内", i+1, a, lo, hi)
		}
	}
}

// TestModelInvariantProperty：随机/边界输入下，传播模式总时长永不超过 B，
// 朴素模式总时长永不超过 Σ shares。
func TestModelInvariantProperty(t *testing.T) {
	cases := [][]time.Duration{
		{ms(1), ms(1), ms(1)},
		{ms(800), ms(800), ms(800)},
		{ms(10), ms(500), ms(799)},
		{ms(250), ms(250), ms(250)},
		{ms(0), ms(100), ms(100)},
	}
	for _, w := range cases {
		for _, s := range schemes {
			nv := ModelChain(s.Shares, w, NaiveIndependent, ms(capB))
			if nv.Total > s.Sum() {
				t.Fatalf("朴素总时长 %v 超过 Σ份额 %v", nv.Total, s.Sum())
			}
			pv := ModelChain(s.Shares, w, PropagatedRemaining, ms(capB))
			if pv.Total > ms(capB) {
				t.Fatalf("传播总时长 %v 超过 B=800（scheme=%s work=%v）", pv.Total, s.Name, w)
			}
		}
	}
}

func TestPercentileSorted(t *testing.T) {
	s := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if got := PercentileSorted(s, 50); got != 5 {
		t.Fatalf("p50 应为 5，实为 %v", got)
	}
	if got := PercentileSorted(s, 99); got != 10 {
		t.Fatalf("p99 应为 10，实为 %v", got)
	}
	if got := PercentileSorted(s, 95); got != 10 { // ceil(0.95*10)-1 = 9 → idx9 = 10
		t.Fatalf("p95 最近秩应为 10，实为 %v", got)
	}
}
