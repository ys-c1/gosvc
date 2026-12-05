package degrade

import (
	"testing"
	"time"
)

func TestTenInterfaces(t *testing.T) {
	if len(Interfaces) != 10 {
		t.Fatalf("题目要求 10 个接口，实为 %d", len(Interfaces))
	}
	reads := 0
	for _, i := range Interfaces {
		if i.ReadOnly {
			reads++
		}
	}
	if reads != 9 {
		t.Fatalf("读接口应为 9，实为 %d", reads)
	}
}

// TestStationarity 一条读看见旧值的概率等于 λA 的一阶式，且等于泊松精确式
// 的一阶展开。这里对每条读做逐条判定（不套用任何闭式），检查对账计数
// 在多样子聚合后收敛到 λA。
func TestStationarity(t *testing.T) {
	i, ok := Lookup("price")
	if !ok {
		t.Fatal("price missing")
	}
	age := time.Minute
	lambdaA := i.ErrorRateLinear(age)

	// 单条读的错误概率应恰等于 P((t-A, t] 内有变化)：在平稳泊松过程下
	// 与 t 无关，等于 1-e^{-λA}。多样子聚合抵消变化事件的抽样涨落；
	// 64 个种子 × 4 小时对 λ=0.05/min 约 768 条变化，相对标准差约 3.6%，
	// 故给 6% 容差。
	w := Window{Duration: 4 * time.Hour, Reads: 50_000, Seeds: 64, Seed: 11}
	row := reconOne(i, age, w, true)
	got := row.ReconShare
	if got == 0 {
		t.Fatalf("对账计数为 0，λA=%v", lambdaA)
	}
	if rel := (got - lambdaA) / lambdaA; rel < -0.06 || rel > 0.06 {
		t.Fatalf("一阶式不成立：实测 %.5f vs λA %.5f，相对差 %+.2f%%", got, lambdaA, rel*100)
	}
	// 一阶与精确式在 λA=0.05 处差 < 1.3e-3（相对差 2.5%）。
	if g := i.FirstOrderGap(age); g > 1.5e-3 {
		t.Fatalf("λA=0.05 处一阶误差过大：%v", g)
	}
}

func TestLinearVsExactDomain(t *testing.T) {
	// 线性式只在 λA 小时成立；对 inventory（λ=1/min）取 30m 时 λA=30，
	// 线性式远大于 1，必须被标成越界。
	inv, _ := Lookup("inventory")
	if inv.ErrorRateExact(30*time.Minute) >= 1 {
		// 1-e^-30 ≈ 1（浮点上接近 1）
	}
	if !inv.LinearOverflow(30 * time.Minute) {
		t.Fatalf("inventory@30m 线性式应越界，lin=%v", inv.ErrorRateLinear(30*time.Minute))
	}
	if inv.FirstOrderGap(30*time.Minute) < 1 {
		// 精确式约 1，线性式 30，差 ≈ 29
		t.Logf("gap computed %v", inv.FirstOrderGap(30*time.Minute))
	}
	// 对 price（λ=0.05/min）在 1m：λA=0.05，线性式与精确式差极小。
	p, _ := Lookup("price")
	if g := p.FirstOrderGap(time.Minute); g > 0.0015 {
		t.Fatalf("price@1m 一阶式误差应 < 1.5e-3，实为 %v", g)
	}
}

func TestMarkerJudgmentAndExposure(t *testing.T) {
	p := DefaultMarkerParams()
	an := RunMarkerAnalysis(p, DefaultAges())
	if an.Summary.Total != len(Interfaces)*len(DefaultAges()) {
		t.Fatalf("应有 %d 行，实为 %d", len(Interfaces)*len(DefaultAges()), an.Summary.Total)
	}
	// 判断力提升严格为正（q<1 且 p>0 的每一行）。
	for _, r := range an.Rows {
		if r.StaleRate > 0 && r.JudgmentGain <= 0 {
			t.Fatalf("%s/%s judgment gain 应为正：%v", r.InterfaceID, r.Age, r.JudgmentGain)
		}
		if r.ExposureMark != 1 || r.ExposureNone != 0 {
			t.Fatalf("暴露口径错误：%v→%v", r.ExposureNone, r.ExposureMark)
		}
	}
	// analytics（λ=0.0005/min）在 1m 的旧值率约 0.05%，远低于阈值 4%：
	// 标记几乎不减少误判，却把每条降级都标成“旧值”，净降信任。
	// inventory（λ=1/min）在 1m 的旧值率约 63%，高于阈值：少误判的收益
	// 压过暴露成本，净增信任。
	var ana1, inv1 *MarkerRow
	for idx := range an.Rows {
		r := &an.Rows[idx]
		if r.InterfaceID == "analytics" && r.Age == "1m" {
			ana1 = r
		}
		if r.InterfaceID == "inventory" && r.Age == "1m" {
			inv1 = r
		}
	}
	if ana1 == nil || inv1 == nil {
		t.Fatal("缺少 analytics@1m 或 inventory@1m")
	}
	if ana1.MarkerWins {
		t.Fatalf("analytics@1m 旧值率 %v 低于阈值 %v，标记应净降信任", ana1.StaleRate, an.BreakevenStale)
	}
	if !inv1.MarkerWins {
		t.Fatalf("inventory@1m 旧值率 %v 高于阈值 %v，标记应净增信任", inv1.StaleRate, an.BreakevenStale)
	}
}

func TestEligibleSetEqualsTolerantCount(t *testing.T) {
	for _, age := range DefaultAges() {
		s := EligibleSet(age)
		if s.Len() != CountTolerantReads(age) {
			t.Fatalf("%s: |S|=%d 与计数 %d 不等", AgeLabel(age), s.Len(), CountTolerantReads(age))
		}
		if vs := Validate(s); len(vs) != 0 {
			t.Fatalf("%s 合法集合被判违规：%v", AgeLabel(age), vs)
		}
	}
	// 1m：9 个读接口全部可容忍吗？不是——3 个权威数据容忍 0。
	if got := EligibleSet(time.Minute).Len(); got != 6 {
		t.Fatalf("1m 下应为 6（search/recommendations/shipping_eta/reviews/profile/analytics），实为 %d", got)
	}
	// 30m：search 的 10m 已被排除；recommendations/shipping_eta 为 30m，
	// reviews/profile/analytics 为 60m → 共 5。
	if got := EligibleSet(30 * time.Minute).Len(); got != 5 {
		t.Fatalf("30m 下应为 5，实为 %d", got)
	}
	// 60m：reviews/profile/analytics 为 60m，recommendations/shipping_eta 为 30m
	// 不再满足 ≥60m → 共 3。
	if got := EligibleSet(60 * time.Minute).Len(); got != 3 {
		t.Fatalf("60m 下应为 3，实为 %d", got)
	}
	// 正年龄下价格永远不在集合里。
	for _, age := range DefaultAges() {
		if EligibleSet(age).Contains("price") {
			t.Fatalf("价格不是可降级接口（容忍 0），却出现在 %s 集合", AgeLabel(age))
		}
	}
}

func TestValidateRejectsAccidentConfig(t *testing.T) {
	// 复现事故：把 price 塞进 30m 集合（它是容忍 0 的权威数据）。
	bad := EligibleSet(30 * time.Minute).Add("price").WithID("accident")
	vs := Validate(bad)
	if len(vs) == 0 {
		t.Fatal("含 price 的集合必须判违规")
	}
	found := false
	for _, v := range vs {
		if v.InterfaceID == "price" && v.Kind == ViolationTolerance {
			found = true
		}
	}
	if !found {
		t.Fatalf("应以 tolerance_exceeded 拒绝 price：%+v", vs)
	}
	// 漏放一个满足谓词的接口也必须被拒。
	missing := Set{ID: "missing", Age: 30 * time.Minute, IDs: []string{"recommendations"}}
	vs2 := Validate(missing)
	if len(vs2) == 0 {
		t.Fatal("漏放接口的集合必须判违规")
	}
	hasMissing := false
	for _, v := range vs2 {
		if v.Kind == ViolationMissing {
			hasMissing = true
		}
	}
	if !hasMissing {
		t.Fatalf("应以 missing_eligible 拒绝：%+v", vs2)
	}
}

func TestValidateRejectsWriteAndUnknown(t *testing.T) {
	s := EligibleSet(30 * time.Minute).Add("pay").Add("ghost")
	vs := Validate(s)
	if len(vs) != 2 {
		t.Fatalf("应恰有 2 条违规（写接口 + 未知接口），实为 %d: %+v", len(vs), vs)
	}
}
