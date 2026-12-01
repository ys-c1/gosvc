package health

import (
	"errors"
	"math"
	"testing"
	"time"
)

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestAllowedBandExamplePeriods(t *testing.T) {
	// 题面示例：依赖超时 T=2s，探针周期 P=5s 与 30s。
	cases := []struct {
		name         string
		period       time.Duration
		wantRho      float64
		wantLo       float64
		wantHi       float64 // F=2, hardCap=0.5 -> min(0.5, 2*rho)
		wantQuotaN24 int
	}{
		{"P=5s", 5 * time.Second, 0.4, 0.4, 0.5, 12},
		{"P=10s", 10 * time.Second, 0.2, 0.2, 0.4, 9},
		{"P=20s", 20 * time.Second, 0.1, 0.1, 0.2, 4},
		{"P=30s", 30 * time.Second, 2.0 / 30.0, 2.0 / 30.0, 4.0 / 30.0, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pol := ProbePolicy{Period: tc.period, Timeout: 2 * time.Second, FailureThreshold: 2}
			rho, lo, hi := AllowedBand(pol)
			if !approx(rho, tc.wantRho) || !approx(lo, tc.wantLo) || !approx(hi, tc.wantHi) {
				t.Fatalf("band = rho=%.6f lo=%.6f hi=%.6f，want rho=%.6f lo=%.6f hi=%.6f",
					rho, lo, hi, tc.wantRho, tc.wantLo, tc.wantHi)
			}
			g := NewRatioGuard(24, pol)
			if g.Quota != tc.wantQuotaN24 {
				t.Fatalf("N=24 配额 = %d，want %d（hi=%.4f）", g.Quota, tc.wantQuotaN24, hi)
			}
		})
	}
}

func TestProbeStateThresholds(t *testing.T) {
	pol := ProbePolicy{Period: 5 * time.Second, Timeout: 2 * time.Second, FailureThreshold: 2, SuccessThreshold: 1}
	s := NewProbeState(pol)
	base := time.Unix(0, 0)

	// 启动期第一次失败：仍 Unknown，不产生摘除候选。
	if tr, changed := s.Observe(base, errors.New("timeout")); changed || s.State() != ProbeUnknown {
		t.Fatalf("首次失败应保持 Unknown：changed=%v state=%s tr=%+v", changed, s.State(), tr)
	}
	// 第二次连续失败：Unknown -> NotReady（启动失败，实例从未入池）。
	if _, changed := s.Observe(base.Add(5*time.Second), errors.New("timeout")); !changed || s.State() != ProbeNotReady {
		t.Fatalf("两次失败后应转 NotReady")
	}
	// 一次成功即恢复 Ready（SuccessThreshold=1）。
	tr, changed := s.Observe(base.Add(10*time.Second), nil)
	if !changed || s.State() != ProbeReady || tr.To != ProbeReady || tr.Reason != "recovered_after_success" {
		t.Fatalf("成功后应恢复 Ready：changed=%v state=%s tr=%+v", changed, s.State(), tr)
	}

	// Ready 下连续一次失败不改变状态（阈值未达，避免单次抖动摘流）。
	s.Observe(base.Add(15*time.Second), errors.New("slow"))
	if s.State() != ProbeReady || s.FailStreak() != 1 {
		t.Fatalf("F=2 时单次失败不应降级：state=%s streak=%d", s.State(), s.FailStreak())
	}
	// 第二次连续失败 -> NotReady，这是唯一的摘除候选事件。
	tr, changed = s.Observe(base.Add(20*time.Second), errors.New("timeout"))
	if !changed || tr.From != ProbeReady || tr.To != ProbeNotReady {
		t.Fatalf("第二次失败应 Ready->NotReady：changed=%v tr=%+v", changed, tr)
	}
	// 失败后再来一次失败：保持 NotReady，不重复发迁移。
	if _, changed := s.Observe(base.Add(25*time.Second), errors.New("timeout")); changed {
		t.Fatal("NotReady 持续失败不应重复迁移")
	}
	// 成功恢复。
	if _, changed := s.Observe(base.Add(30*time.Second), nil); !changed || s.State() != ProbeReady {
		t.Fatal("应恢复 Ready")
	}
	if len(s.Transitions()) != 4 { // startup->NR, NR->Ready, Ready->NR, NR->Ready
		t.Fatalf("迁移历史应为 4 条，实为 %d", len(s.Transitions()))
	}
}

func TestRatioGuardCapAndReset(t *testing.T) {
	// P=5s,T=2s,N=24 -> hi=0.5 -> quota=12。
	g := NewRatioGuard(24, ProbePolicy{Period: 5 * time.Second, Timeout: 2 * time.Second, FailureThreshold: 2})
	if g.Quota != 12 {
		t.Fatalf("quota=%d want 12", g.Quota)
	}
	admitted, held := 0, 0
	var last GuardDecision
	for i := 1; i <= 24; i++ {
		d := g.Decide(i) // 第 i 个候选时已有 i 个 NotReady 判定
		last = d
		if d.Admit {
			admitted++
		} else {
			held++
		}
	}
	if admitted != 12 || held != 12 {
		t.Fatalf("24 个候选应放行 12 暂扣 12：admit=%d hold=%d", admitted, held)
	}
	if !last.Tripped {
		t.Fatal("份额 1.0 > hi=0.5 应标记 Tripped")
	}
	// 第 5 个候选时份额 5/24≈0.208 < lo=0.4，不应标记 Correlated。
	g2 := NewRatioGuard(24, ProbePolicy{Period: 5 * time.Second, Timeout: 2 * time.Second, FailureThreshold: 2})
	d5 := g2.Decide(5)
	if d5.Correlated {
		t.Fatal("u=0.208 < lo=0.4 不应判为相关簇")
	}
	// P=10s 时 lo=0.2：第 5 个候选 u=0.208 应标记 Correlated，且配额 9 内全放行。
	g3 := NewRatioGuard(24, ProbePolicy{Period: 10 * time.Second, Timeout: 2 * time.Second, FailureThreshold: 2})
	d := g3.Decide(5)
	if !d.Correlated || !d.Admit {
		t.Fatalf("P=10 第 5 候选应相关且放行：%+v", d)
	}
	// 舰队恢复后 Reset，配额重新计数（模拟 J1 与 J2 两个独立事件簇）。
	g.Reset()
	if g.Admitted() != 0 {
		t.Fatal("Reset 后已放行计数应清零")
	}
	if d := g.Decide(1); !d.Admit {
		t.Fatal("Reset 后第一个候选应重新放行")
	}
}

func TestAggregateTimeoutAndFailure(t *testing.T) {
	// 既有 Aggregate 是 /readyz 的依赖检查入口：失败与超时都必须判 not ok。
	ok, detail := Aggregate(map[string]Check{
		"db":    func() error { return errors.New("connection refused") },
		"cache": func() error { return nil },
	}, 100*time.Millisecond)
	if ok {
		t.Fatal("db 失败时聚合应为不健康")
	}
	if detail["db"] == "" || detail["cache"] != "ok" {
		t.Fatalf("明细异常：%v", detail)
	}

	ok, detail = Aggregate(map[string]Check{
		"slow": func() error { time.Sleep(500 * time.Millisecond); return nil },
	}, 50*time.Millisecond)
	if ok || detail["slow"] != "timeout" {
		t.Fatalf("慢检查应记 timeout 且整体不健康：ok=%v detail=%v", ok, detail)
	}
}

func TestLiveNeverChecksDependencies(t *testing.T) {
	// 存活探针的契约：无论依赖如何，Live() 恒 nil。
	if err := Live(); err != nil {
		t.Fatalf("Live 必须恒健康：%v", err)
	}
}
