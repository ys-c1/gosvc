package limiter

import (
	"testing"
	"time"
)

// 这是题面给出的示例参数：标称速率 100/s，窗口 1s 与 10s。
var demoSpecs = []Spec{
	{RatePerSec: 100, Window: 1 * time.Second},
	{RatePerSec: 100, Window: 10 * time.Second},
}

// 更多窗口长度，用来暴露“交界峰值随 W 线性增长”。
var sweepSpecs = []Spec{
	{RatePerSec: 100, Window: 250 * time.Millisecond},
	{RatePerSec: 100, Window: 500 * time.Millisecond},
	{RatePerSec: 100, Window: 1 * time.Second},
	{RatePerSec: 100, Window: 2 * time.Second},
	{RatePerSec: 100, Window: 5 * time.Second},
	{RatePerSec: 100, Window: 10 * time.Second},
}

func epoch() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) }

func TestQuota(t *testing.T) {
	cases := []struct {
		s    Spec
		want int
	}{
		{Spec{100, time.Second}, 100},
		{Spec{100, 10 * time.Second}, 1000},
		{Spec{10, 1500 * time.Millisecond}, 15},
		{Spec{3, 500 * time.Millisecond}, 2}, // 1.5 向上取整为 2
		{Spec{0, time.Second}, 0},
	}
	for _, c := range cases {
		if got := c.s.Quota(); got != c.want {
			t.Errorf("%v 配额应为 %d，实为 %d", c.s, c.want, got)
		}
	}
}

// 命题：固定窗口在交界处的峰值 = q(前格满载) + q(后格满载) = 2q，
// 而 q = ceil(RW)，所以 R 固定时峰值与 W 成正比。
func TestFixedBoundaryPeakProportionalToWindow(t *testing.T) {
	for _, s := range sweepSpecs {
		q := s.Quota()
		// 边界两侧各发 q 个，落在边界前后 W/10 的窄带里。
		wl := BoundaryBurst(q, s.Window/10)
		arr := wl(epoch(), 2*s.Window, s)
		f := NewFixed(s, epoch())
		allowed := Simulate(f, arr)
		peak, _ := MaxInSpan(allowed, s.Window)
		want := 2 * q
		if peak != want {
			t.Errorf("%v：交界峰值应为 2q=%d，实为 %d", s, want, peak)
		}
		// 用 R*W 表达：峰值 = 2*ceil(RW) ≈ 2RW，与 W 线性相关。
		if got, ratio := peak, float64(peak)/float64(s.RatePerSec*s.Window.Seconds()); ratio < 1.99 || ratio > 2.01 {
			t.Errorf("%v：峰值 %d 应为标称 R*W 的 2 倍，实为 %.3f 倍", s, got, ratio)
		}
		t.Logf("%-38v q=%-4d 交界峰值=%-4d 标称W内=%-6.0f 占比=%.0f%%",
			s, q, peak, s.RatePerSec*s.Window.Seconds(), 100*float64(peak)/(s.RatePerSec*s.Window.Seconds()))
	}
}

// 固定窗口按物理 W 打点：前 W/2 + 后 W/2 全放行，任意长度 W 的区间都是 2q。
func TestFixedHalfWindowEachSide(t *testing.T) {
	s := Spec{RatePerSec: 100, Window: 10 * time.Second}
	q := s.Quota()
	// 边界前 W/2 内 q 个、边界后 W/2 内 q 个——这是真实流量里最自然的“前一分钟末尾
	// 与后一分钟开头都放满”的形态。
	wl := BoundaryBurst(q, s.Window/2)
	arr := wl(epoch(), 2*s.Window, s)
	f := NewFixed(s, epoch())
	allowed := Simulate(f, arr)
	peak, start := MaxInSpan(allowed, s.Window)
	if peak != 2*q {
		t.Fatalf("应为 2q=%d，实为 %d", 2*q, peak)
	}
	t.Logf("跨边界 W 内峰值=%d（从 %s 起），配额 q=%d", peak, start.Format(time.RFC3339Nano), q)
}

// 命题：滑动窗口对任意长度不超过 W 的区间，放行数都不超过 q，交界尖峰被压到 ≤ q。
func TestSlidingCapsBoundaryPeak(t *testing.T) {
	for _, s := range demoSpecs {
		q := s.Quota()
		wl := BoundaryBurst(q, s.Window/10) // 边界两侧各 q 个
		arr := wl(epoch(), 2*s.Window, s)
		sl := NewSliding(s)
		allowed := Simulate(sl, arr)
		peak, _ := MaxInSpan(allowed, s.Window)
		if peak > q {
			t.Errorf("%v：滑动窗口 W 内峰值 %d 超过配额 %d", s, peak, q)
		}
		t.Logf("%-38v q=%-4d 到达=%d 放行=%d 滑动峰值=%d", s, q, len(arr), len(allowed), peak)
	}
}

// 滑动窗口对均匀流量不误杀：稳态放行速率应接近标称 R。
func TestSlidingUniformThroughput(t *testing.T) {
	for _, s := range demoSpecs {
		horizon := 5 * s.Window
		arr := Uniform(s.RatePerSec)(epoch(), horizon, s)
		sl := NewSliding(s)
		allowed := Simulate(sl, arr)
		want := int(s.RatePerSec * horizon.Seconds())
		if got := len(allowed); got < want*95/100 || got > want*105/100 {
			t.Errorf("%v：均匀流量放行 %d，期望约 %d", s, got, want)
		}
	}
}

// 滑动窗口的精确性：任意时刻，最近 W 内的放行数 ≤ q；且窗口滑动后额度能恢复。
func TestSlidingInvariant(t *testing.T) {
	s := Spec{RatePerSec: 100, Window: time.Second}
	q := s.Quota()
	sl := NewSliding(s)
	base := epoch()
	// 一次性打 3q 个请求到同一瞬间。
	for i := 0; i < 3*q; i++ {
		if i < q {
			if !sl.Allow(base) {
				t.Fatalf("第 %d 个应放行", i+1)
			}
			continue
		}
		if sl.Allow(base) {
			t.Fatalf("第 %d 个应被拒（配额 %d）", i+1, q)
		}
	}
	if c := sl.Count(base); c != q {
		t.Fatalf("最近 W 内计数应为 %d，实为 %d", q, c)
	}
	// 整整一个 W 之后，最老的那批滑出窗口，额度恢复 q。
	if c := sl.Count(base.Add(s.Window)); c != 0 {
		t.Fatalf("W 之后计数应归零，实为 %d", c)
	}
	if !sl.Allow(base.Add(s.Window)) {
		t.Fatal("W 之后应重新放行")
	}
}

// 滑动窗口的内存代价：窗口内最多保留 q 条时间戳，即 O(R*W)。
func TestSlidingTimestampMemory(t *testing.T) {
	for _, s := range demoSpecs {
		sl := NewSliding(s)
		base := epoch()
		wl := Uniform(s.RatePerSec)
		arr := wl(base, s.Window, s) // 恰好一个窗口的流量
		for _, at := range arr {
			sl.Allow(at)
		}
		// 窗口是半开的 (now-W, now]：W 整点那一刻，epoch 本身那条已经滑出。
		got := sl.Count(base.Add(s.Window - time.Nanosecond))
		if got != s.Quota() {
			t.Errorf("%v：窗口内应保留 %d 条时间戳，实为 %d", s, s.Quota(), got)
		}
		if got := sl.Count(base.Add(s.Window)); got != s.Quota()-1 {
			t.Errorf("%v：W 整点后应剩 %d 条，实为 %d", s, s.Quota()-1, got)
		}
		// 反证固定窗口：它只存一个计数器，不存时间戳。
	}
}

// 2W 跨度内固定窗口最多 3q：相邻两个交界各贡献一部分，说明观察跨度越长，
// 相对标称的倍数越高，但单窗口尖峰仍是 2q。
func TestFixedTwoWindowSpan(t *testing.T) {
	for _, s := range demoSpecs {
		q := s.Quota()
		wl := BoundaryBurst(q, s.Window/10)
		arr := wl(epoch(), 2*s.Window, s)
		f := NewFixed(s, epoch())
		allowed := Simulate(f, arr)
		peak, _ := MaxInSpan(allowed, 2*s.Window)
		if peak > 3*q {
			t.Errorf("%v：任意2W内峰值 %d 超过 3q=%d", s, peak, 3*q)
		}
		t.Logf("%-38v 任意2W内峰值=%d (3q=%d) 总放行=%d", s, peak, 3*q, len(allowed))
	}
}

// 网格化：按 W/2 切片，展示交界两侧都被放满。
func TestGridShowsBothSidesFull(t *testing.T) {
	s := Spec{RatePerSec: 100, Window: 2 * time.Second}
	q := s.Quota()
	arr := BoundaryBurst(q, s.Window/10)(epoch(), 2*s.Window, s)
	f := NewFixed(s, epoch())
	allowed := Simulate(f, arr)
	// 第 1 个交界在 2s，落在网格下标 1（1s–2s）与 2（2s–3s）。
	cells := GridCounts(allowed, epoch(), 8, s.Window/2)
	t.Logf("%v 按 W/2 网格计数：%v", s, cells)
	if cells[1] != q || cells[2] != q {
		t.Fatalf("交界两侧应各放满 q=%d：%v", q, cells)
	}
}

func BenchmarkSlidingAllow(b *testing.B) {
	s := Spec{RatePerSec: 100, Window: 10 * time.Second}
	sl := NewSliding(s)
	t0 := epoch()
	for i := 0; i < b.N; i++ {
		sl.Allow(t0.Add(time.Duration(i) * time.Millisecond))
	}
}
