package overload

import (
	"reflect"
	"testing"
)

func TestCatalogCardinalityAndDegradationSets(t *testing.T) {
	n6 := CatalogN6()
	n20 := CatalogN20()
	if n6.Size != 6 || len(n6.Domains) != 6 {
		t.Fatalf("N6 目录基数应为 6，got size=%d len=%d", n6.Size, len(n6.Domains))
	}
	if n20.Size != 20 || len(n20.Domains) != 20 {
		t.Fatalf("N20 目录基数应为 20，got size=%d len=%d", n20.Size, len(n20.Domains))
	}
	// 降级序必须是 0..N-1 的一个排列，且 Criticality = Order+1。
	for _, c := range []*Catalog{n6, n20} {
		seen := map[int]bool{}
		for i, d := range c.Domains {
			if d.DegradeOrder != i {
				t.Fatalf("%s 第 %d 个域 DegradeOrder=%d", c.Key, i, d.DegradeOrder)
			}
			if d.Criticality != i+1 {
				t.Fatalf("%s/%s Criticality=%d 应为 %d", c.Key, d.ID, d.Criticality, i+1)
			}
			if seen[d.DegradeOrder] {
				t.Fatalf("DegradeOrder 重复: %d", d.DegradeOrder)
			}
			seen[d.DegradeOrder] = true
			if d.TierName != d.Tier.String() {
				t.Fatalf("TierName 与 Tier 不一致: %s", d.ID)
			}
		}
	}
}

func TestPlannedKSequences(t *testing.T) {
	cfg := DefaultConfig()
	B := cfg.BudgetB()
	cases := []struct {
		cat  *Catalog
		want map[float64]int
	}{
		{CatalogN6(), map[float64]int{1: 0, 1.5: 1, 2: 2, 3: 3}},
		{CatalogN20(), map[float64]int{1: 0, 1.5: 1, 2: 4, 3: 10}},
	}
	for _, tc := range cases {
		prev := -1
		for _, lv := range cfg.Levels {
			k := PlannedK(tc.cat, lv, B)
			if k != tc.want[lv] {
				t.Errorf("%s L=%g PlannedK=%d want %d", tc.cat.Key, lv, k, tc.want[lv])
			}
			if k < prev {
				t.Errorf("%s k 应随过载单调不减: L=%g k=%d prev=%d", tc.cat.Key, lv, k, prev)
			}
			prev = k
			set := PlannedSet(tc.cat, lv, B)
			if len(set) != k {
				t.Errorf("%s L=%g PlannedSet 长度 %d != k %d", tc.cat.Key, lv, len(set), k)
			}
		}
	}
	n6 := CatalogN6()
	got3 := PlannedSet(n6, 3, B)
	want3 := []string{"d0-rec", "d1-mkt", "d2-profile"}
	if !reflect.DeepEqual(got3, want3) {
		t.Fatalf("N6@3 激活集 = %v want %v", got3, want3)
	}
	n20 := CatalogN20()
	got20 := PlannedSet(n20, 3, B)
	if len(got20) != 10 {
		t.Fatalf("N20@3 应摘除 10 个非核心域，got %d", len(got20))
	}
	for i, d := range n20.Domains[:10] {
		if got20[i] != d.ID || d.Tier != TierNonCore {
			t.Fatalf("N20@3 前缀第 %d 个不是非核心域: %s/%s", i, got20[i], d.ID)
		}
	}
}

func TestTokenBucketRefillAndReject(t *testing.T) {
	b := NewTokenBucket(10, 10, 0) // 10 token/s，满桶 10
	for i := 0; i < 10; i++ {
		if !b.Allow(0) {
			t.Fatalf("满桶前 10 次应放行，第 %d 次被拒", i+1)
		}
	}
	if b.Allow(0) {
		t.Fatal("桶空后应拒绝")
	}
	// 推进 1s 应补 10 个令牌。
	for i := 0; i < 10; i++ {
		if !b.Allow(1000) {
			t.Fatalf("补令牌后第 %d 次应放行", i+1)
		}
	}
	if b.Allow(1000) {
		t.Fatal("补满后再取应拒绝")
	}
	// 推进 0.5s 只补 5 个（容量封顶不超过 capacity）。
	b2 := NewTokenBucket(10, 10, 0)
	for i := 0; i < 10; i++ {
		b2.Allow(0)
	}
	got := 0
	for i := 0; i < 6; i++ {
		if b2.Allow(500) {
			got++
		}
	}
	if got != 5 {
		t.Fatalf("0.5s 应补 5 令牌，放行 %d", got)
	}
}

// TestLadderControllerConverges 用累计到达数驱动控制器，验证它在 3× 需求下
// 收敛到计划前缀 k（N6=3 / N20=10），且在 1× 下保持 k=0。
func TestLadderControllerConverges(t *testing.T) {
	cfg := DefaultConfig()
	for _, tc := range []struct {
		cat   *Catalog
		level float64
		wantK int
	}{
		{CatalogN6(), 1, 0},
		{CatalogN6(), 3, 3},
		{CatalogN20(), 3, 10},
		{CatalogN20(), 2, 4},
	} {
		c := NewLadderController(cfg, tc.cat)
		// 每 200ms 一个控制周期，按 level*Rate0*0.2s 注入到达计数（累计口径）。
		for tick := 1; tick <= 100; tick++ { // 到 20s
			nowMS := float64(tick) * cfg.ControlIntervalS * 1000
			for i, d := range tc.cat.Domains {
				n := int(d.Rate0 * tc.level * cfg.ControlIntervalS)
				for k := 0; k < n; k++ {
					c.CountArrival(i)
				}
			}
			c.Control(nowMS)
		}
		if c.K() != tc.wantK {
			t.Errorf("%s L=%g 控制器终态 k=%d want %d（trace 末 cand=%d）",
				tc.cat.Key, tc.level, c.K(), tc.wantK, c.Trace[len(c.Trace)-1].CandidateK)
		}
	}
}

func TestRunDeterministic(t *testing.T) {
	cfg := DefaultConfig()
	// 同一 scenario ID + 固定种子：ID 只用于记录标签，不参与机制，两次必须逐字段一致。
	r1 := RunScenario("det", CatalogN6(), ModeFlat, 3.0, cfg)
	r2 := RunScenario("det", CatalogN6(), ModeFlat, 3.0, cfg)
	if !reflect.DeepEqual(r1, r2) {
		t.Fatal("同参数固定种子两次运行结果必须逐字段一致")
	}
}

func TestFlatThreeXAllDomainsDegradedTogether(t *testing.T) {
	cfg := DefaultConfig()
	r := RunScenario("unit-n6-flat-L3", CatalogN6(), ModeFlat, 3.0, cfg)
	spread, shareDev := domainRateSpread(r)
	if spread >= 0.05 {
		t.Fatalf("不分级 3× 各域错误率应齐平，极差=%.4f", spread)
	}
	if shareDev >= 0.02 {
		t.Fatalf("错误占比应闭合流量占比，最大偏差=%.4f", shareDev)
	}
	core := tierAgg(r, TierCore.String())
	if core.ErrRate <= 0.5 {
		t.Fatalf("不分级 3× 核心必须被显著拖垮，core err=%.4f", core.ErrRate)
	}
	if r.DB.FirstCollapseMS < 0 {
		t.Fatal("不分级 3× 共享 DB 应发生崩塌")
	}
	if !(r.DB.FirstQueueCritMS > 0 && r.FirstCoreErrorMS > r.DB.FirstQueueCritMS) {
		t.Fatalf("共享下游阈值穿越应早于首个核心错误: qcrit=%.0f coreErr=%.0f",
			r.DB.FirstQueueCritMS, r.FirstCoreErrorMS)
	}
}

func TestTieredThreeXProtectsCoreAndShedsNonCore(t *testing.T) {
	cfg := DefaultConfig()
	r6 := RunScenario("unit-n6-tiered-L3", CatalogN6(), ModeTiered, 3.0, cfg)
	if r6.FinalK != 3 || r6.PlannedK != 3 {
		t.Fatalf("N6 分级 3× k=%d planned=%d", r6.FinalK, r6.PlannedK)
	}
	st := SteadyRowOf(r6, 2)
	if st.CoreErrRate != 0 || st.CoreAvail != 1 {
		t.Fatalf("稳态核心应零错误全可用: coreErr=%.6f avail=%.4f", st.CoreErrRate, st.CoreAvail)
	}
	if st.NCShed != st.NCOffered || st.NCUnavail < 0.999 {
		t.Fatalf("稳态非核心应被整域摘除: ncOff=%d shed=%d unavail=%.4f", st.NCOffered, st.NCShed, st.NCUnavail)
	}
	if r6.DB.FirstCollapseMS > 0 {
		t.Fatalf("分级策略下共享 DB 不应崩塌，got collapse@%.0f", r6.DB.FirstCollapseMS)
	}
	r20 := RunScenario("unit-n20-tiered-L3", CatalogN20(), ModeTiered, 3.0, cfg)
	st20 := SteadyRowOf(r20, 2)
	if r20.FinalK != 10 || st20.NCShed != st20.NCOffered || st20.CoreErrRate != 0 {
		t.Fatalf("N20 分级 3× 异常: k=%d nc %d/%d coreErr=%.6f",
			r20.FinalK, st20.NCShed, st20.NCOffered, st20.CoreErrRate)
	}
}

func TestLabelSwapControlIdentical(t *testing.T) {
	cfg := DefaultConfig()
	base := RunScenario("unit-swap-base", CatalogN6(), ModeFlat, 3.0, cfg)
	swapped := CatalogN6().SwapTierLabels("d0-rec", "d5-pay")
	swap := RunScenario("unit-swap", swapped, ModeSwap, 3.0, cfg)
	bm := map[string]*DomainResult{}
	for _, d := range base.Domains {
		bm[d.ID] = d
	}
	for _, sd := range swap.Domains {
		bd := bm[sd.ID]
		if bd.Offered != sd.Offered || bd.Err5xx != sd.Err5xx || bd.OK != sd.OK ||
			bd.Timeout != sd.Timeout || bd.DBFail != sd.DBFail {
			t.Fatalf("标签交换后域 %s 物理计数不一致: base=%+v swap=%+v", sd.ID, bd, sd)
		}
	}
}

func TestMonitoringSamplesCloseToTotals(t *testing.T) {
	cfg := DefaultConfig()
	r := RunScenario("unit-closure", CatalogN6(), ModeTiered, 2.0, cfg)
	agg := map[string]*DomainResult{}
	for _, d := range r.Domains {
		agg[d.ID] = &DomainResult{}
	}
	for _, s := range r.SecSamples {
		d := agg[s.DomainID]
		d.Offered += s.Offered
		d.OK += s.OK
		d.Err5xx += s.Timeout + s.DBFail
		d.Shed += s.Shed
		d.RateLimited += s.RateLimited
	}
	for _, dr := range r.Domains {
		m := agg[dr.ID]
		if m.Offered != dr.Offered || m.OK != dr.OK || m.Err5xx != dr.Err5xx ||
			m.Shed != dr.Shed || m.RateLimited != dr.RateLimited {
			t.Fatalf("监控秒级汇总与总账不闭合: %s", dr.ID)
		}
	}
}
