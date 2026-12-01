package bench

import (
	"testing"
	"time"

	"gosvc/internal/mw"
)

var exampleTiers = []struct {
	name string
	rate float64
}{
	{"basic", 5},
	{"standard", 20},
	{"premium", 100},
}

func limitOf(p Pair) mw.Limit { return mw.Limit{Rate: p.Rate, Burst: p.Capacity} }

var durations = []time.Duration{
	1 * time.Second, 5 * time.Second, 30 * time.Second,
	2 * time.Minute, 10 * time.Minute, 30 * time.Minute,
}

// 主表：三档 × 六个时长，实际压测拒绝数与解析预测逐项对照。
// 每档按“到达强度 = 2× 该档速率”加压，即相同相对压力。
func TestTiersAgainstPrediction(t *testing.T) {
	t.Log("tier         r     C    load  duration     sent     rej    pred")
	for _, d := range durations {
		for _, tier := range exampleTiers {
			p := Pair{Rate: tier.rate, Capacity: tier.rate * 5}
			r := Run(tier.name, limitOf(p), 2*tier.rate, d)
			if r.Rejected != r.PredictedRejected() {
				t.Errorf("%s %v: 实际拒绝 %d ≠ 预测 %d", tier.name, d, r.Rejected, r.PredictedRejected())
			}
			t.Logf("%s", r)
		}
	}
}

// 同容量、不同速率：短时突发表现趋同，只有持续压力才分开。
func TestSameCapacityDifferentRate(t *testing.T) {
	slow := Pair{Rate: 20, Capacity: 100}
	fast := Pair{Rate: 100, Capacity: 100}

	// 0.5s、同一绝对到达强度 200/s：slow 与 fast 都收到 100 个请求，
	// 都未超过各自的突发额度 100（两侧 C 相同），拒绝数同为 0。
	sa := Run("slow", limitOf(slow), 200, 500*time.Millisecond)
	fa := Run("fast", limitOf(fast), 200, 500*time.Millisecond)
	t.Logf("0.5s  %s", sa)
	t.Logf("0.5s  %s", fa)
	if sa.Sent != fa.Sent || sa.Rejected != fa.Rejected {
		t.Fatalf("短时突发应趋同：slow %d/%d，fast %d/%d", sa.Allowed(), sa.Sent, fa.Allowed(), fa.Sent)
	}

	// 持续 10s、同一到达强度 200/s：slow 放行 C+rT=300，fast 放行 1100（未满 2001），
	// 差 Δr·T=800。只有进入持续压力，速率差才暴露。
	long := 10 * time.Second
	la := Run("slow", limitOf(slow), 200, long)
	lb := Run("fast", limitOf(fast), 200, long)
	t.Logf("10s   %s", la)
	t.Logf("10s   %s", lb)
	if diff := lb.Allowed() - la.Allowed(); diff < 799 || diff > 801 {
		t.Fatalf("10s 放行差应约为 Δr·T=800，实为 %d", diff)
	}
	if _, ok := AliasTime(slow, fast); ok {
		t.Fatalf("ΔC=0 时不应存在别名时长")
	}
}

// 存在别名：C=500,r=5 与 C=100,r=20 是反序档（高速率配小容量），
// 在 T*=ΔC/Δr=400/15≈26.67s 时拒绝次数完全相同。
// 注意符号：rej_a−rej_b = −ΔC−Δr·T = 15T−400（a=低速率大容量）。
func TestAliasThenSeparate(t *testing.T) {
	a := Pair{Rate: 5, Capacity: 500}
	b := Pair{Rate: 20, Capacity: 100}
	tstar, ok := AliasTime(a, b)
	if !ok {
		t.Fatal("反序档应存在别名时长")
	}
	t.Logf("T* = −ΔC/Δr = −400/−15 = %.2fs", tstar.Seconds())

	const load = 40.0 // 两侧同一绝对到达强度
	for _, delta := range []time.Duration{2 * time.Second, 10 * time.Second} {
		for _, sign := range []int{-1, 1} {
			d := tstar + time.Duration(sign)*delta
			ra := Run("a", limitOf(a), load, d)
			rb := Run("b", limitOf(b), load, d)
			diff := ra.Rejected - rb.Rejected
			if diff < 0 {
				diff = -diff
			}
			// 解析差 |Δr·ΔT − ΔC| 在 T* 两侧对称增长：|15·δ|。
			want := 15 * delta.Seconds()
			t.Logf("T*%+v  rej(a)=%d rej(b)=%d |Δ|=%d (want≈%.0f)", time.Duration(sign)*delta, ra.Rejected, rb.Rejected, diff, want)
			if float64(diff) < want-1.5 || float64(diff) > want+1.5 {
				t.Fatalf("T*%+v 两侧拒绝差应约 %.0f，实为 %d", time.Duration(sign)*delta, want, diff)
			}
		}
	}

	// 别名点处两边应完全一致（允许计数取整的 1 次差）。
	ea := Run("a", limitOf(a), load, tstar)
	eb := Run("b", limitOf(b), load, tstar)
	if diff := ea.Rejected - eb.Rejected; diff < -1 || diff > 1 {
		t.Fatalf("别名点两侧拒绝应相同，实为 %d 与 %d", ea.Rejected, eb.Rejected)
	}
	t.Logf("T*=%.2fs  rej(a)=%d rej(b)=%d", tstar.Seconds(), ea.Rejected, eb.Rejected)
}

// 可区分搭配集合随时长单调变宽：短测只分得出容量差，长测才分得出速率差。
// 候选取题设三档（同序 C=5r），差值 |ΔC+Δr·T| 随时长严格增长。
func TestDistinguishableSetWidens(t *testing.T) {
	cands := []Pair{
		{Rate: 5, Capacity: 25},
		{Rate: 20, Capacity: 100},
		{Rate: 100, Capacity: 500},
	}
	prev := 0
	for _, d := range durations {
		pairs := DistinguishablePairs(cands, 200, d)
		t.Logf("%8.0fs  可区分 %d/%d 对", d.Seconds(), len(pairs), 3)
		for _, p := range pairs {
			t.Logf("           %v ↔ %v", p[0], p[1])
		}
		if len(pairs) < prev {
			t.Fatalf("可区分对数应随时长单调不减：%v 从 %d 降到 %d", d, prev, len(pairs))
		}
		prev = len(pairs)
	}
	if prev != 3 {
		t.Fatalf("30 分钟长测应能区分全部 3 对，实为 %d", prev)
	}
}

// 单次观测无法同时定出速率与容量：C+r·T 只有一条方程。
// 跨两个及以上时长才有两条方程，可唯一反解。
func TestSingleDurationCannotSeparateRateFromCapacity(t *testing.T) {
	p := Pair{Rate: 20, Capacity: 100}
	r := Run("std", limitOf(p), 200, 10*time.Second)
	t.Logf("%s", r)

	// 10s 单点：r̂ = allowed/T = (C+rT)/T = r + C/T = 20+10 = 30。
	if diff := r.InferredRate() - 30; diff < -0.1 || diff > 0.1 {
		t.Fatalf("单点速率估计应为 r+C/T=30，实为 %.2f", r.InferredRate())
	}

	// 两点反解：C+r·5=A5，C+r·30=A30 ⇒ r=(A30−A5)/25，C=A5−5r。
	r5 := Run("std", limitOf(p), 200, 5*time.Second)
	r30 := Run("std", limitOf(p), 200, 30*time.Second)
	rate := float64(r30.Allowed()-r5.Allowed()) / 25
	capacity := float64(r5.Allowed()) - 5*rate
	t.Logf("两点反解：r=%.3f C=%.1f（真值 20, 100）", rate, capacity)
	if diff := rate - 20; diff < -0.5 || diff > 0.5 {
		t.Fatalf("两点反解速率应≈20，实为 %.3f", rate)
	}
	if diff := capacity - 100; diff < -1 || diff > 1 {
		t.Fatalf("两点反解容量应≈100，实为 %.1f", capacity)
	}
}
