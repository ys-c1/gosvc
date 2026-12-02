package warmup

import (
	"math"
	"testing"
	"time"
)

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func TestDefaultSpecInterval(t *testing.T) {
	s := DefaultSpec()
	if lo, hi, ok := s.Interval(); !ok || lo != 10 || hi != 29 {
		t.Fatalf("区间=[%v,%v] ok=%v，期望 [10,29]", lo, hi, ok)
	}
	if s.LowerBound() != 10 || s.UpperBound() != 29 {
		t.Fatalf("边界错误：lo=%v hi=%v", s.LowerBound(), s.UpperBound())
	}
	// 上界由扩容生效时限压住：E 收紧到 8s（< C/R+b_max=11）时区间为空。
	s.DeadlineSec = 8
	if _, _, ok := s.Interval(); ok {
		t.Fatal("E=8s 时区间应为空")
	}
}

func TestColdQuotaAndFormula(t *testing.T) {
	s := DefaultSpec() // R=100 C=1000 λ=200 S=120
	cases := []struct {
		tw float64
		b  float64 // B(Tw)
		d  float64 // 突发时长
		o  float64 // 解析过载
	}{
		{0, 1000, 10, 800},
		{5, 500, 5, 400},
		{10, 0, 0, 0},
		{60, 0, 0, 0},
	}
	for _, c := range cases {
		if got := s.ColdQuota(c.tw); got != c.b {
			t.Errorf("Tw=%v B=%v，期望 %v", c.tw, got, c.b)
		}
		if got := s.BurstSeconds(c.tw); !near(got, c.d, 1e-9) {
			t.Errorf("Tw=%v d=%v，期望 %v", c.tw, got, c.d)
		}
		if got := s.Overload(c.tw); !near(got, c.o, 1e-9) {
			t.Errorf("Tw=%v O=%v，期望 %v", c.tw, got, c.o)
		}
	}
}

func TestCapacityByDeadline(t *testing.T) {
	s := DefaultSpec()
	cases := []struct {
		tw       float64
		capacity float64
		lossPct  float64
	}{
		{0, 8850, 0},
		{5, 7350, 16.94915254237288},
		{10, 5850, 33.89830508474576},
		{60, 0, 100},
	}
	for _, c := range cases {
		if got := s.CapacityByDeadline(c.tw); got != c.capacity {
			t.Errorf("Tw=%v 时限内容量=%v，期望 %v", c.tw, got, c.capacity)
		}
		if got := s.CapacityLossRatio(c.tw) * 100; !near(got, c.lossPct, 1e-9) {
			t.Errorf("Tw=%v 损失=%.12f%%，期望 %.12f%%", c.tw, got, c.lossPct)
		}
	}
}

// goldenRow 是一台新实例在四组实验中的对账基准（与 artifacts/warmup/results.json 同源）。
type goldenRow struct {
	group                         string
	tw                            float64
	id                            string
	join                          float64
	seed                          float64
	requested, admitted, rejected int
	exact, monitor, dev           float64
	burst, end                    float64
	saturated                     bool
}

var goldenRows = []goldenRow{
	// G0：不预热，三台冷启动满桶入池，全部被打满。
	{"G0", 0, "N1", 0, 1000, 24000, 12999, 11001, 799, 799, 0, 9.99999999999998, 9.99999999999998, true},
	{"G0", 0, "N2", 0.5, 1000, 23900, 12949, 10951, 799, 749, -50, 9.99999999999998, 10.49999999999998, true},
	{"G0", 0, "N3", 1, 1000, 23800, 12899, 10901, 799, 799, 0, 9.99999999999998, 10.99999999999998, true},
	// G5：预热 5s，低于下界 10s，桶内剩 500，三台仍被打满。
	{"G5", 5, "N1", 5, 500, 23000, 12000, 11000, 400, 400, 0, 4.999999999999998, 9.999999999999998, true},
	{"G5", 5, "N2", 5.5, 500, 22900, 11950, 10950, 400, 350, -50, 4.999999999999998, 10.499999999999998, true},
	{"G5", 5, "N3", 6, 500, 22800, 11900, 10900, 400, 400, 0, 4.999999999999998, 10.999999999999998, true},
	// G10：恰好下界，入池即空桶，零过载。
	{"G10", 10, "N1", 10, 0, 22000, 11000, 11000, 0, 0, 0, 0, 10, false},
	{"G10", 10, "N2", 10.5, 0, 21900, 10950, 10950, 0, 0, 0, 0, 10.5, false},
	{"G10", 10, "N3", 11, 0, 21800, 10900, 10900, 0, 0, 0, 0, 11, false},
	// G60：超过上界 29s，时限内零新容量；入池即稳态，零过载。
	{"G60", 60, "N1", 60, 0, 12000, 6000, 6000, 0, 0, 0, 0, 60, false},
	{"G60", 60, "N2", 60.5, 0, 11900, 5950, 5950, 0, 0, 0, 0, 60.5, false},
	{"G60", 60, "N3", 61, 0, 11800, 5900, 5900, 0, 0, 0, 0, 61, false},
}

var goldenGroupTotals = map[string]struct {
	adm, rej       int
	exact, monitor float64
	dev            float64
	saturated      int
}{
	"G0":  {38847, 32853, 2397, 2347, -50, 3},
	"G5":  {35850, 32850, 1200, 1150, -50, 3},
	"G10": {32850, 32850, 0, 0, 0, 0},
	"G60": {17850, 17850, 0, 0, 0, 0},
}

// TestGoldenFourGroups 用确定性仿真逐项核对四组 × 三台新实例的全部台账数字，
// 并确认老实例 O1–O3 在稳态下始终零过载（「老实例稳得很」）。
func TestGoldenFourGroups(t *testing.T) {
	for _, gtw := range []struct {
		id string
		tw float64
	}{{"G0", 0}, {"G5", 5}, {"G10", 10}, {"G60", 60}} {
		s := DefaultSpec()
		s.WarmupSeconds = gtw.tw
		r := Simulate(s, gtw.id)

		got := goldenGroupTotals[gtw.id]
		if r.NewAdmitted != got.adm || r.NewRejected != got.rej {
			t.Errorf("%s 放行/拒绝=%d/%d，期望 %d/%d", gtw.id, r.NewAdmitted, r.NewRejected, got.adm, got.rej)
		}
		if !near(r.Overload, got.exact, 1e-9) || !near(r.MonitorOver, got.monitor, 1e-9) || !near(r.MonitorDev, got.dev, 1e-9) {
			t.Errorf("%s 台账/监控/偏差=%v/%v/%v，期望 %v/%v/%v", gtw.id, r.Overload, r.MonitorOver, r.MonitorDev, got.exact, got.monitor, got.dev)
		}
		if r.SaturatedN != got.saturated {
			t.Errorf("%s 打满台数=%d，期望 %d", gtw.id, r.SaturatedN, got.saturated)
		}
		if r.OldOverload != 0 {
			t.Errorf("%s 老实例过载合计=%v，期望 0", gtw.id, r.OldOverload)
		}

		for _, want := range goldenRows {
			if want.group != gtw.id {
				continue
			}
			var in *Instance
			for i := range r.Instances {
				if r.Instances[i].ID == want.id && r.Instances[i].Cold {
					in = &r.Instances[i]
				}
			}
			if in == nil {
				t.Fatalf("%s 缺少实例 %s", gtw.id, want.id)
			}
			if in.JoinAt != want.join || in.SeedTokens != want.seed {
				t.Errorf("%s/%s 入池/令牌=%v/%v，期望 %v/%v", gtw.id, want.id, in.JoinAt, in.SeedTokens, want.join, want.seed)
			}
			if in.Requested != want.requested || in.Admitted != want.admitted || in.Rejected != want.rejected {
				t.Errorf("%s/%s 请求/放行/拒绝=%d/%d/%d，期望 %d/%d/%d",
					gtw.id, want.id, in.Requested, in.Admitted, in.Rejected, want.requested, want.admitted, want.rejected)
			}
			if !near(in.Overload, want.exact, 1e-9) || !near(in.MonitorOver, want.monitor, 1e-9) ||
				!near(in.MonitorOver-in.Overload, want.dev, 1e-9) {
				t.Errorf("%s/%s 台账/监控/偏差=%v/%v/%v，期望 %v/%v/%v",
					gtw.id, want.id, in.Overload, in.MonitorOver, in.MonitorOver-in.Overload,
					want.exact, want.monitor, want.dev)
			}
			if !near(in.BurstSec, want.burst, 1e-9) || !near(in.OverloadEnd, want.end, 1e-9) {
				t.Errorf("%s/%s 过载时长/终止=%.15f/%.15f，期望 %.15f/%.15f",
					gtw.id, want.id, in.BurstSec, in.OverloadEnd, want.burst, want.end)
			}
			if in.Saturated != want.saturated {
				t.Errorf("%s/%s saturated=%v，期望 %v", gtw.id, want.id, in.Saturated, want.saturated)
			}
		}
	}
}

// TestMonitorAlignmentDeviation 单独复现 N2 类（入池落在 0.5s）的监控少计：
// 1s 对齐桶按整秒上限扣减，秒中入池/耗尽的半个突发秒被系统性少计 50 次。
func TestMonitorAlignmentDeviation(t *testing.T) {
	s := DefaultSpec()
	s.WarmupSeconds = 0
	r := Simulate(s, "G0")
	var n2 *Instance
	for i := range r.Instances {
		if r.Instances[i].ID == "N2" {
			n2 = &r.Instances[i]
		}
	}
	if n2 == nil {
		t.Fatal("缺少 N2")
	}
	if n2.Overload != 799 || n2.MonitorOver != 749 {
		t.Fatalf("N2 台账=%v 监控=%v，期望 799/749", n2.Overload, n2.MonitorOver)
	}
	// 偏差恰好来自两个跨整秒的半截桶各被少计。
	if d := n2.MonitorOver - n2.Overload; d != -50 {
		t.Fatalf("N2 偏差=%v，期望 -50", d)
	}
}

func TestGatePhases(t *testing.T) {
	start := time.Unix(0, 0)
	g := Gate{Start: start, Warmup: 10 * time.Second}
	if g.Ready(start) || g.Phase(start) != "warming" {
		t.Fatal("预热起点应为 warming 且未就绪")
	}
	if g.Remaining(start.Add(3*time.Second)) != 7*time.Second {
		t.Fatal("剩余预热时间计算错误")
	}
	if !g.Ready(start.Add(10 * time.Second)) {
		t.Fatal("预热结束应就绪（含边界时刻）")
	}
	var zero Gate
	if !zero.Ready(start) {
		t.Fatal("Warmup=0 的门应立即就绪")
	}
}
