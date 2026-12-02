package rl

import (
	"testing"
	"time"
)

const (
	// C 是下游依赖监控给出的容量上限：1000 次下游调用/秒。
	C = 1000
	// Q 是普通入口限流的请求级配额：10 请求/秒（与 api.DefaultOptions 一致）。
	Q = 10
)

// fakeClock 返回固定时间，保证整轮回放停在同一个计费窗口、桶保持满额突发。
func fakeClock() Clock {
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	return func() time.Time { return t0 }
}

// fourRules 是四个批量接口、恰好四条换算规则。
// 示例批量取 10 与 500，单项系数取 5 与 100，两两组合。
func fourRules() Ruleset {
	return Ruleset{
		{Endpoint: "E1 /batch/small-light", BatchSize: 10, ItemFactor: 5, Share: 1, Margin: 1},
		{Endpoint: "E2 /batch/small-heavy", BatchSize: 10, ItemFactor: 100, Share: 1, Margin: 1},
		{Endpoint: "E3 /batch/large-light", BatchSize: 500, ItemFactor: 5, Share: 1, Margin: 1},
		{Endpoint: "E4 /batch/large-heavy", BatchSize: 500, ItemFactor: 100, Share: 1, Margin: 1},
	}
}

// 命题一：入口限流对放大系数无效，实际压力 = 请求数 × 放大系数。
// 事故回放：放大系数 100 的批量接口被刷，20 个请求进入入口，下游收到 2000 次调用。
func TestProof1_NaiveLimitIgnoresAmplification(t *testing.T) {
	now := fakeClock()
	// 批量 B=100、单项系数 f=1 → 每请求放大系数 W=100。
	incident := Rule{Endpoint: "incident", BatchSize: 100, ItemFactor: 1, Share: 1, Margin: 1}
	if incident.Weight() != 100 {
		t.Fatalf("事故接口放大系数应为 100，实为 %d", incident.Weight())
	}

	// 入口配额只有 10/秒，突发 20 个请求：请求级桶只放进 10 个、拒 10 个。
	naive := Simulate(incident, 20, Q, C, true, now)
	if naive.Requests != 10 || naive.Rejected != 10 {
		t.Fatalf("入口限流应按请求数放行 10 个、拒 10 个，实为 放=%d 拒=%d", naive.Requests, naive.Rejected)
	}
	// 每个放行请求展开成 100 次下游调用：实际压力 = 请求数 × 放大系数。
	if got := naive.Requests * incident.Weight(); got != 1000 {
		t.Fatalf("下游调用应为 10×100=1000，实为 %d", got)
	}
	// 1000/1000 恰好贴线（占满容量，未严格越过）；真正的超载由下面的完整突发证明。
	if naive.LoadRatio() != 1 || naive.Overload() {
		t.Fatalf("该场景应贴线（占比 100%%、未超载），实为 占比=%v 超载=%v",
			naive.LoadRatio(), naive.Overload())
	}

	// 事故原文场景：20 个请求全部进入入口（配额抬到 20/窗口）→ 下游 2000 次调用（=2×C）。
	fullBurst := Simulate(incident, 20, 20, C, true, now)
	if fullBurst.Requests != 20 || fullBurst.Downstream.Called != 2000 {
		t.Fatalf("20 请求 × 系数100 应产生 2000 次下游调用，实为 请求=%d 调用=%d",
			fullBurst.Requests, fullBurst.Downstream.Called)
	}
	if fullBurst.LoadRatio() != 2.0 {
		t.Fatalf("压力倍数应为 2.0，实为 %v", fullBurst.LoadRatio())
	}
	t.Logf("命题一：入口只数请求数，下游实际压力 = %d 请求 × W=%d = %d 次调用（容量 C=%d）",
		fullBurst.Requests, incident.Weight(), fullBurst.Downstream.Called, C)
}

// 命题二：按放大系数折算（每请求扣 W 个下游调用额度）能把下游压在容量内。
func TestProof2_WeightedLimitCapsDownstream(t *testing.T) {
	now := fakeClock()

	heavy := Rule{Endpoint: "E2", BatchSize: 10, ItemFactor: 100, Share: 1, Margin: 1} // W=1000
	light := Rule{Endpoint: "E1", BatchSize: 10, ItemFactor: 5, Share: 1, Margin: 1}   // W=50

	// 同样 20 个重请求突发：加权限流只放进 1 个（1×1000=C），下游恰好压在容量上。
	weighted := Simulate(heavy, 20, Q, C, false, now)
	if weighted.Requests != 1 || weighted.Rejected != 19 {
		t.Fatalf("加权限流应只放行 1 个重请求，实为 放=%d 拒=%d", weighted.Requests, weighted.Rejected)
	}
	if weighted.Downstream.Called != C || weighted.Overload() {
		t.Fatalf("下游调用应被压在 %d 且不超载，实为 %d", C, weighted.Downstream.Called)
	}

	// 对照：同样 20 个请求走普通入口限流（配额 20/窗口全放行），下游被打到 20000，直接超载。
	naive := Simulate(heavy, 20, 20, C, true, now)
	if naive.Downstream.Called != 20000 || !naive.Overload() {
		t.Fatalf("普通入口限流下下游应收到 20000 次并超载，实为 %d", naive.Downstream.Called)
	}

	// 轻请求 W=50：20 个突发只消耗 1000 额度，全部放行也不超载，证明折算没有一刀切。
	lightRes := Simulate(light, 20, Q, C, false, now)
	if lightRes.Requests != 20 || lightRes.Overload() {
		t.Fatalf("轻请求应全部放行且不超载，实为 放=%d 调用=%d",
			lightRes.Requests, lightRes.Downstream.Called)
	}
	t.Logf("命题二：加权桶 重请求放 %d/20（下游=%d≤C），轻请求放 %d/20（下游=%d）",
		weighted.Requests, weighted.Downstream.Called, lightRes.Requests, lightRes.Downstream.Called)
}

// 命题三（代价）：加权限流会误伤小批量请求。
// 重批量先占满共享下游额度，随后的小批量轻请求被连带拒绝，尽管它们本身很便宜。
func TestProof3_CollateralDamageOnSmallBatch(t *testing.T) {
	now := fakeClock()
	heavy := Rule{Endpoint: "E2", BatchSize: 10, ItemFactor: 100, Share: 1, Margin: 1} // W=1000
	light := Rule{Endpoint: "E1", BatchSize: 10, ItemFactor: 5, Share: 1, Margin: 1}   // W=50

	// 1 个重请求 + 9 个轻请求：普通入口桶（10/窗口）按请求数全部放行，
	// 下游收到 1×1000 + 9×50 = 1450 次，越过容量 1000 → 超载。
	naive := SimulateMixed(heavy, light, 1, 9, Q, C, true, now)
	mixNaiveCalls := naive.HeavyAllowed*heavy.Weight() + naive.LightAllowed*light.Weight()
	if naive.HeavyAllowed != 1 || naive.LightAllowed != 9 || mixNaiveCalls != 1450 || !naive.Downstream.Overloaded {
		t.Fatalf("普通限流下混合流量应 10 请求全放行、下游 1450 且超载，实为 重放=%d 轻放=%d 调用=%d",
			naive.HeavyAllowed, naive.LightAllowed, mixNaiveCalls)
	}

	// 加权桶：重请求吃掉全部 1000 额度，9 个轻请求一个都放不进 → 误伤率 100%。
	weighted := SimulateMixed(heavy, light, 1, 9, Q, C, false, now)
	if weighted.HeavyAllowed != 1 || weighted.LightAllowed != 0 || weighted.LightRejected != 9 {
		t.Fatalf("加权限流下应 1 重全放、9 轻全拒，实为 重放=%d 轻放=%d 轻拒=%d",
			weighted.HeavyAllowed, weighted.LightAllowed, weighted.LightRejected)
	}
	if got := weighted.LightFalseRejectPct(); got != 100 {
		t.Fatalf("小批量误伤率应为 100%%，实为 %.1f%%", got)
	}
	if weighted.Downstream.Overloaded {
		t.Fatalf("加权限流下下游不应超载")
	}
	t.Logf("命题三：保护下游的代价是小批量误伤率 %.0f%%（%d/%d 轻请求被重请求挤掉）",
		weighted.LightFalseRejectPct(), weighted.LightRejected, weighted.LightTotal)
}

// 命题四：放大系数与配额的换算规则集合，规则数 = 批量接口数 = 4。
func TestProof4_RulesetOneRulePerBatchEndpoint(t *testing.T) {
	rs := fourRules()
	if err := rs.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(rs) != 4 {
		t.Fatalf("规则数应等于批量接口数 4，实为 %d", len(rs))
	}

	wantQuota := map[string]int{
		"E1 /batch/small-light": 20, // C/50
		"E2 /batch/small-heavy": 1,  // C/1000
		"E3 /batch/large-light": 0,  // floor(C/2500)
		"E4 /batch/large-heavy": 0,  // floor(C/50000)
	}
	wantWeight := map[string]int{
		"E1 /batch/small-light": 50,
		"E2 /batch/small-heavy": 1000,
		"E3 /batch/large-light": 2500,
		"E4 /batch/large-heavy": 50000,
	}
	for _, r := range rs {
		if r.Weight() != wantWeight[r.Endpoint] {
			t.Fatalf("%s 放大系数应为 %d，实为 %d", r.Endpoint, wantWeight[r.Endpoint], r.Weight())
		}
		if r.Quota(C) != wantQuota[r.Endpoint] {
			t.Fatalf("%s 换算配额应为 %d，实为 %d", r.Endpoint, wantQuota[r.Endpoint], r.Quota(C))
		}
	}

	// E3/E4 单请求重量超过桶容量：配额为 0 且必须收紧批量大小（硬上限）。
	e3, e4 := rs[2], rs[3]
	if !e3.NeedsHardCap(C) || !e4.NeedsHardCap(C) {
		t.Fatalf("E3/E4 应触达批量硬上限")
	}
	if cap3 := e3.HardCap(C); cap3 != 200 { // floor(C/f)=floor(1000/5)
		t.Fatalf("E3 批量硬上限应为 200，实为 %d", cap3)
	}
	if cap4 := e4.HardCap(C); cap4 != 10 { // floor(1000/100)
		t.Fatalf("E4 批量硬上限应为 10，实为 %d", cap4)
	}
	if _, err := New(float64(C), float64(C), fakeClock()).Allow(e4.Weight()); err != ErrWeightTooLarge {
		t.Fatalf("W=50000 的单请求应被桶直接拒绝")
	}

	// 安全余量与份额换算：rho=0.8、独占份额 s=1 时 E1 配额从 20 降到 16。
	margin := Rule{Endpoint: "m", BatchSize: 10, ItemFactor: 5, Share: 1, Margin: 0.8}
	if margin.Quota(C) != 16 {
		t.Fatalf("rho=0.8 下 E1 配额应为 16，实为 %d", margin.Quota(C))
	}
	// 共享份额 s=0.25：四接口平分容量，E1 配额 = floor(250/50)=5。
	shared := Rule{Endpoint: "s", BatchSize: 10, ItemFactor: 5, Share: 0.25, Margin: 1}
	if shared.Quota(C) != 5 {
		t.Fatalf("s=0.25 下 E1 配额应为 5，实为 %d", shared.Quota(C))
	}
}

// 命题五：四组批量大小的下游压力与依赖监控比对；超载组写出批量、系数与占比偏差。
func TestProof5_FourGroupPressureVsMonitor(t *testing.T) {
	now := fakeClock()
	rs := fourRules()

	type row struct {
		rule     Rule
		naive    Result // 普通入口限流（Q=10/秒）下的真实下游压力
		weighted Result // 加权限流下的下游压力
	}
	var rows []row
	for _, r := range rs {
		rows = append(rows, row{
			rule:     r,
			naive:    Simulate(r, Q, Q, C, true, now),  // 一个满额窗口：放进 Q 个请求
			weighted: Simulate(r, Q, Q, C, false, now), // 同样 10 个请求突发，加权桶裁决
		})
	}

	t.Log("批量 B | 单项 f | 放大 W=B×f | 普通限流下游压力 | 容量占比 | 偏差% | 监控判定")
	for _, x := range rows {
		st := "正常"
		if x.naive.Overload() {
			st = "超载"
		} else if x.naive.LoadRatio() >= 1 {
			st = "贴线"
		}
		t.Logf("B=%-4d f=%-4d W=%-6d 下游=%-6d 占比=%6.1f%% 偏差=%+8.1f%% %s | 加权后下游=%d",
			x.rule.BatchSize, x.rule.ItemFactor, x.rule.Weight(),
			x.naive.Downstream.Called, x.naive.LoadRatio()*100, x.naive.DeviationPct(), st,
			x.weighted.Downstream.Called)

		// 加权限流在任何一组都不允许把下游压过容量。
		if x.weighted.Overload() {
			t.Fatalf("%s 加权限流后仍超载：%d>%d", x.rule.Endpoint, x.weighted.Downstream.Called, C)
		}
	}

	// 逐组断言监控比对结论与占比偏差。普通限流一个窗口放进 Q=10 个请求：
	// E1 500/1000=50%（未超载）；E2 10000/1000=1000%（超载 +900%）；
	// E3 25000/1000=2500%（超载 +2400%）；E4 500000/1000=50000%（超载 +49900%）。
	loads := map[string]float64{}
	for _, x := range rows {
		loads[x.rule.Endpoint] = x.naive.LoadRatio()
	}
	if loads["E1 /batch/small-light"] != 0.5 { // 500/1000，50% 头间，未超载
		t.Fatalf("E1 容量占比应为 0.5，实为 %v", loads["E1 /batch/small-light"])
	}
	e2 := rows[1].naive // 10000/1000，超载 +900%
	if !e2.Overload() || e2.BatchSize != 10 || e2.ItemFactor != 100 || e2.Weight != 1000 || e2.DeviationPct() != 900 {
		t.Fatalf("E2 超载数据不符：B=%d f=%d W=%d 偏差=%v%%", e2.BatchSize, e2.ItemFactor, e2.Weight, e2.DeviationPct())
	}
	e3 := rows[2].naive // 25000/1000，超载 +2400%
	if !e3.Overload() || e3.BatchSize != 500 || e3.ItemFactor != 5 || e3.Weight != 2500 || e3.DeviationPct() != 2400 {
		t.Fatalf("E3 超载数据不符：B=%d f=%d W=%d 偏差=%v%%", e3.BatchSize, e3.ItemFactor, e3.Weight, e3.DeviationPct())
	}
	e4 := rows[3].naive // 500000/1000，超载 +49900%
	if !e4.Overload() || e4.BatchSize != 500 || e4.ItemFactor != 100 || e4.Weight != 50000 || e4.DeviationPct() != 49900 {
		t.Fatalf("E4 超载数据不符：B=%d f=%d W=%d 偏差=%v%%", e4.BatchSize, e4.ItemFactor, e4.Weight, e4.DeviationPct())
	}

	// 超载组在加权限流下：E3/E4 单请求即超桶容量，全部硬拒绝，下游零调用。
	if rows[2].weighted.Requests != 0 || rows[2].weighted.Downstream.Called != 0 {
		t.Fatalf("E3 单请求 W=2500>C，应全部硬拒绝，下游 0 调用")
	}
	if rows[3].weighted.Requests != 0 || rows[3].weighted.Downstream.Called != 0 {
		t.Fatalf("E4 单请求 W=50000>C，应全部硬拒绝，下游 0 调用")
	}
}
