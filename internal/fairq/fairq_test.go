package fairq

import (
	"testing"
	"time"
)

// TestMicroExample5vs50 固化题定字面示例（小客户 5、大客户 50，delta=0）：
// FIFO 下小客户平均等待 52τ=0.52s；客户轮转降到 5τ=0.05s（10.4 倍）。
func TestMicroExample5vs50(t *testing.T) {
	jobs := BuildPair(5, 50) // L 块 50 先入队，S 块 5 后入队
	if len(jobs) != 55 {
		t.Fatalf("jobs = %d, want 55", len(jobs))
	}
	tau := DefaultService

	fifo := Simulate(jobs, OrderFIFO(jobs), 0)
	fs := TenantStats(fifo, CustomerS, time.Hour)
	fl := TenantStats(fifo, CustomerL, time.Hour)
	if fs.Mean != 52*tau {
		t.Errorf("FIFO S mean = %v, want 520ms", fs.Mean)
	}
	if fs.Max != 54*tau {
		t.Errorf("FIFO S max = %v, want 540ms", fs.Max)
	}
	if fl.Mean != 245*time.Millisecond { // 24.5τ = 245ms
		t.Errorf("FIFO L mean = %v, want 245ms", fl.Mean)
	}

	rr := Simulate(jobs, OrderTenantRR(jobs), 0)
	rs := TenantStats(rr, CustomerS, time.Hour)
	rl := TenantStats(rr, CustomerL, time.Hour)
	if rs.Mean != 5*tau {
		t.Errorf("RR S mean = %v, want 50ms", rs.Mean)
	}
	if rs.Max != 9*tau {
		t.Errorf("RR S max = %v, want 90ms", rs.Max)
	}
	if rl.Mean != 292*time.Millisecond { // 29.2τ
		t.Errorf("RR L mean = %v, want 292ms", rl.Mean)
	}

	// 工作守恒 + 等服务时长 + t=0 全到：总等待是顺序不变量
	// ΣW = N(N-1)/2·τ = 55*54/2*10ms = 14.85s（FIFO 与 RR 相同）。
	if fs.WaitSum+fl.WaitSum != 14850*time.Millisecond {
		t.Errorf("FIFO total wait = %v, want 14.85s", fs.WaitSum+fl.WaitSum)
	}
	if rs.WaitSum+rl.WaitSum != 14850*time.Millisecond {
		t.Errorf("RR total wait = %v, want 14.85s", rs.WaitSum+rl.WaitSum)
	}
	// 小客户改善倍数 > 10
	if float64(fs.Mean)/float64(rs.Mean) < 10 {
		t.Errorf("S wait reduction = %.2fx, want >= 10x", float64(fs.Mean)/float64(rs.Mean))
	}
	t.Logf("micro 5:50  FIFO S mean=%v max=%v | RR S mean=%v max=%v (%.1fx)",
		fs.Mean, fs.Max, rs.Mean, rs.Max, float64(fs.Mean)/float64(rs.Mean))
}

// TestG3ScaledDepth1000 固化监控实验的题定组 G3（比例 5:50 放大到 D=1000
// → S=91、L=909）与基准切换开销 0.5ms 的关键数字。
func TestG3ScaledDepth1000(t *testing.T) {
	jobs := BuildScaled(5, 50, Depth)
	nS, nL := 0, 0
	for _, j := range jobs {
		switch j.Tenant {
		case CustomerS:
			nS++
		case CustomerL:
			nL++
		}
	}
	if nS != 91 || nL != 909 {
		t.Fatalf("G3 counts S=%d L=%d, want 91/909", nS, nL)
	}

	fifo := Simulate(jobs, OrderFIFO(jobs), DefaultSwitchCost)
	rr := Simulate(jobs, OrderTenantRR(jobs), DefaultSwitchCost)

	fs := TenantStats(fifo, CustomerS, DefaultDeadline)
	rs := TenantStats(rr, CustomerS, DefaultDeadline)
	fl := TenantStats(fifo, CustomerL, DefaultDeadline)
	rl := TenantStats(rr, CustomerL, DefaultDeadline)

	// FIFO：S 均值 ≈ (909 + 45)·10ms + 0.5ms 切换 = 9.5405s；91 个全部超 5s。
	if d := absDur(fs.Mean - 9540500*time.Microsecond); d > time.Millisecond {
		t.Errorf("FIFO G3 S mean = %v, want ~9.5405s", fs.Mean)
	}
	if fs.TimeoutN != 91 {
		t.Errorf("FIFO G3 S timeout = %d, want 91", fs.TimeoutN)
	}
	if fs.ExcessMean < 4500*time.Millisecond || fs.ExcessMean > 4600*time.Millisecond {
		t.Errorf("FIFO G3 S excess mean = %v, want ~4.54s", fs.ExcessMean)
	}
	// RR：S 均值 ≈ 91·(10+0.5)ms = 0.9555s；无超时。
	if d := absDur(rs.Mean - 955500*time.Microsecond); d > 2*time.Millisecond {
		t.Errorf("RR G3 S mean = %v, want ~0.9555s", rs.Mean)
	}
	if rs.TimeoutN != 0 {
		t.Errorf("RR G3 S timeout = %d, want 0", rs.TimeoutN)
	}
	// 改善约 10 倍（9.5405 / 0.9555 ≈ 9.98）。
	ratio := float64(fs.Mean) / float64(rs.Mean)
	if ratio < 9 {
		t.Errorf("RR improvement = %.2fx, want >= 9x", ratio)
	}
	// 吞吐代价略降：RR 较 FIFO 约 -0.9%（182 次切换 × 0.5ms）。
	loss := ThroughputLossPct(Makespan(rr), Makespan(fifo), Depth)
	if loss < 0.7 || loss > 1.2 {
		t.Errorf("RR throughput loss vs FIFO = %.3f%%, want ~0.9%%", loss)
	}
	t.Logf("G3 D=1000  FIFO S mean=%v timeout=%d excessMean=%v thr=%.2f | "+
		"RR S mean=%v timeout=%d thr=%.2f loss=%.2f%% | L timeout FIFO=%d RR=%d",
		fs.Mean, fs.TimeoutN, fs.ExcessMean, float64(Depth)/Makespan(fifo).Seconds(),
		rs.Mean, rs.TimeoutN, float64(Depth)/Makespan(rr).Seconds(), loss,
		fl.TimeoutN, rl.TimeoutN)
}

// TestFourRatioGroupsFIFOSqueeze 验证四组比例下 FIFO 小客户 100% 超时，
// 且小客户平均等待随大客户占比单调上升（线性挤压规律）。
func TestFourRatioGroupsFIFOSqueeze(t *testing.T) {
	groups := []struct {
		id       string
		wS, wL   int
		wantNS   int
		wantMean time.Duration // FIFO S 均值近似（含一次切换开销）
	}{
		{"G1", 5, 5, 500, 7495500 * time.Microsecond}, // (500+249.5)τ + δ
		{"G2", 5, 15, 250, 8745500 * time.Microsecond},
		{"G3", 5, 50, 91, 9540500 * time.Microsecond},
		{"G4", 5, 100, 48, 9755500 * time.Microsecond},
	}
	var prevMean time.Duration
	for i, g := range groups {
		jobs := BuildScaled(g.wS, g.wL, Depth)
		nS := 0
		for _, j := range jobs {
			if j.Tenant == CustomerS {
				nS++
			}
		}
		if nS != g.wantNS {
			t.Errorf("%s nS = %d, want %d", g.id, nS, g.wantNS)
		}
		recs := Simulate(jobs, OrderFIFO(jobs), DefaultSwitchCost)
		st := TenantStats(recs, CustomerS, DefaultDeadline)
		if st.TimeoutN != nS {
			t.Errorf("%s FIFO S timeout = %d, want all %d", g.id, st.TimeoutN, nS)
		}
		if d := absDur(st.Mean - g.wantMean); d > 2*time.Millisecond {
			t.Errorf("%s FIFO S mean = %v, want ~%v", g.id, st.Mean, g.wantMean)
		}
		if i > 0 && st.Mean <= prevMean {
			t.Errorf("%s mean %v not greater than previous %v (skew must worsen S wait)",
				g.id, st.Mean, prevMean)
		}
		prevMean = st.Mean
		t.Logf("%s ratio %d:%d nS=%d FIFO S mean=%v max=%v timeout=%d excessMax=%v",
			g.id, g.wS, g.wL, nS, st.Mean, st.Max, st.TimeoutN, st.ExcessMax)
	}
}

// TestZeroOverheadThroughputInvariant 证明零切换开销下所有顺序的排空时间相同
// （工作守恒），即 RR 的吞吐下降只来自切换成本而非调度顺序本身。
func TestZeroOverheadThroughputInvariant(t *testing.T) {
	jobs := BuildScaled(5, 50, Depth)
	orders := map[string][]int{
		"fifo":            OrderFIFO(jobs),
		"rr":              OrderTenantRR(jobs),
		"class":           OrderClassPriority(jobs),
		"wrr":             OrderResourceWRR(jobs, 3, 7),
		"drr":             OrderDRRQuota(jobs, 10),
	}
	want := Depth * DefaultService // 10s
	for name, order := range orders {
		recs := Simulate(jobs, order, 0)
		if ms := Makespan(recs); ms != want {
			t.Errorf("%s makespan = %v, want %v (order must not change work-conserving drain)",
				name, ms, want)
		}
	}
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
