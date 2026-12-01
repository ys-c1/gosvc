package retry

import (
	"testing"
	"time"
)

func TestConcurrencyPeakHalfOpen(t *testing.T) {
	// 首尾相接的两个区间在峰值上应记为 1，不重叠的才累加。
	times := []time.Duration{0, 10 * time.Millisecond, 20 * time.Millisecond}
	durs := []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}
	if got := ConcurrencyPeak(times, durs); got != 1 {
		t.Fatalf("首尾相接应峰值为 1，实为 %d", got)
	}
	// 三个区间在同一点重叠应记为 3。
	times = []time.Duration{0, 0, 0}
	durs = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}
	if got := ConcurrencyPeak(times, durs); got != 3 {
		t.Fatalf("完全重叠应峰值为 3，实为 %d", got)
	}
}

func TestPercentileSorted(t *testing.T) {
	xs := []time.Duration{1, 2, 3, 4, 5}
	if got := Percentile(xs, 0.5); got != 3 {
		t.Fatalf("p50 应为 3，实为 %v", got)
	}
	if got := Percentile(xs, 0); got != 1 {
		t.Fatalf("p0 应为 1，实为 %v", got)
	}
	if got := Percentile(xs, 1); got != 5 {
		t.Fatalf("p100 应为 5，实为 %v", got)
	}
	if got := Percentile(nil, 0.5); got != 0 {
		t.Fatalf("空输入应为 0，实为 %v", got)
	}
}

func TestSimulateWaveDeterministic(t *testing.T) {
	a := SimulateWave(New(Config{Base: 200 * time.Millisecond, Jitter: 0.5}, 9), 50, 3)
	b := SimulateWave(New(Config{Base: 200 * time.Millisecond, Jitter: 0.5}, 9), 50, 3)
	for i := range a {
		for j := range a[i] {
			if a[i][j] != b[i][j] {
				t.Fatalf("同 seed 应完全可复现：attempt=%d i=%d %v != %v", i, j, a[i][j], b[i][j])
			}
		}
	}
}

func TestRunStormPeakShrinksWithJitter(t *testing.T) {
	cfg := StormConfig{Requests: 500, Attempts: 3, Service: 20 * time.Millisecond,
		Base: 200 * time.Millisecond, Seed: 5}
	cfg.Jitter = 0.05
	low := RunStorm(cfg)
	cfg.Jitter = 0.5
	high := RunStorm(cfg)
	if high.Peak >= low.Peak {
		t.Fatalf("抖动加宽后峰值应下降：0.05→%d，0.5→%d", low.Peak, high.Peak)
	}
	if high.P99 <= low.NoJitterP99 {
		// 抖动确实会拉长尾延迟，至少不该比零抖动还短。
		t.Fatalf("抖动后的 P99 %v 不应短于零抖动 P99 %v", high.P99, low.NoJitterP99)
	}
}

func TestRunStormWavesSurface(t *testing.T) {
	r := RunStorm(StormConfig{Requests: 100, Attempts: 3, Service: 10 * time.Millisecond,
		Base: 100 * time.Millisecond, Jitter: 0.5, Seed: 3})
	if len(r.Waves) != 3 {
		t.Fatalf("应有 3 轮时序，实为 %d", len(r.Waves))
	}
	if len(r.Trace) == 0 || r.Trace[len(r.Trace)-1] != 0 {
		t.Fatalf("时序记录应以 0 收尾，实为 %v", r.Trace)
	}
	if r.Peak <= 0 || r.Peak > r.Total {
		t.Fatalf("峰值应在 (0, 总重试数] 内，实为 %d/%d", r.Peak, r.Total)
	}
}

// 防回归：抖动为 0 时所有请求的到达时刻完全一致，峰值应等于请求数。
func TestZeroJitterStacks(t *testing.T) {
	r := RunStorm(StormConfig{Requests: 200, Attempts: 2, Service: 10 * time.Millisecond,
		Base: 100 * time.Millisecond, Jitter: 0, Seed: 1})
	if r.Peak != 200 {
		t.Fatalf("零抖动应整批同时到达，峰值应为 200，实为 %d", r.Peak)
	}
	if r.Waves[0].Span != 0 {
		t.Fatalf("零抖动首轮跨度应为 0，实为 %v", r.Waves[0].Span)
	}
}
