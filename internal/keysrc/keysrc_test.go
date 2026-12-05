package keysrc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"gosvc/internal/idem"
	"gosvc/internal/model"
)

// repoRoot 从测试工作目录（internal/keysrc）向上找含 analysis/data 的仓库根。
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if _, err := os.Stat(filepath.Join(dir, "analysis", "data", "click-scenario.json")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("找不到仓库根（analysis/data/click-scenario.json）")
	return ""
}

func loadTestScenario(t *testing.T) *Scenario {
	t.Helper()
	sc, err := LoadScenario(filepath.Join(repoRoot(t), "analysis", "data", "click-scenario.json"))
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

// 规则集合基数必须等于可用业务唯一标识数（题面：规则数等于标识数 = 4）。
func TestRuleSetCardinalityEqualsIdentifiers(t *testing.T) {
	if len(Catalog) != 4 {
		t.Fatalf("业务唯一标识目录应为 4，实际 %d", len(Catalog))
	}
	rs := Rules()
	if len(rs) != len(Catalog) {
		t.Fatalf("规则数 %d 不等于标识数 %d", len(rs), len(Catalog))
	}
	seen := map[string]bool{}
	for i, r := range rs {
		if r.ID == "" || r.KeyPrefix == "" {
			t.Fatalf("第 %d 条规则为空", i)
		}
		if seen[r.ID] {
			t.Fatalf("规则 ID 重复：%s", r.ID)
		}
		seen[r.ID] = true
		if r.ExtraRoundTrips < 0 || r.ExtraRoundTrips > 1 {
			t.Fatalf("规则 %s 的额外往返数异常：%d", r.ID, r.ExtraRoundTrips)
		}
	}
	// 题面指定的“业务单号先取号、多一次往返”必须在目录里显式存在。
	on, ok := RuleByID("order_no")
	if !ok || on.ExtraRoundTrips != 1 {
		t.Fatalf("R1 order_no 应存在且 ExtraRoundTrips=1：%+v ok=%v", on, ok)
	}
}

// 命题一的核心：毫秒级时间戳键对两次不同点击必然不同，真实 idem.Store 必然执行两次。
func TestTimestampKeyNecessityOnRealStore(t *testing.T) {
	const tenant = "acme"
	cases := []struct {
		name   string
		t1MS   int64
		delta  int64
		bucket int64
	}{
		{"题面示例 200ms", 1796551200902, 200, 1},
		{"题面示例 5s", 1796551200258, 5000, 1},
		{"任意 37ms 以上间隔", 1000000, 37, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k1 := LegacyTimestampKey(tenant, tc.t1MS, tc.bucket)
			k2 := LegacyTimestampKey(tenant, tc.t1MS+tc.delta, tc.bucket)
			if k1 == k2 {
				t.Fatalf("间隔 %dms 的毫秒时间戳键不应相同：%s", tc.delta, k1)
			}
			st := idem.New(60 * time.Second)
			calls := 0
			fn := func() *model.Resp {
				calls++
				return &model.Resp{Code: 200, Body: []byte("order-created")}
			}
			_, hit1 := st.Do(k1, fn)
			_, hit2 := st.Do(k2, fn)
			if hit1 || hit2 {
				t.Fatalf("两个不同键都应未命中：hit1=%v hit2=%v", hit1, hit2)
			}
			if calls != 2 {
				t.Fatalf("时间戳键不同 ⇒ 下单函数应执行 2 次，实际 %d（产生两个订单）", calls)
			}
			// 对照组：同一个键（业务单号复用）第二次必须命中、只执行一次。
			same := OrderNoKey(tenant, "NO-20261206-G1-0001")
			calls2 := 0
			fn2 := func() *model.Resp { calls2++; return &model.Resp{Code: 200} }
			_, hA := st.Do(same, fn2)
			_, hB := st.Do(same, fn2)
			if hA || !hB || calls2 != 1 {
				t.Fatalf("同业务键应只执行一次：hA=%v hB=%v calls=%d", hA, hB, calls2)
			}
		})
	}
}

// 公式 q(δ)=min(δ/r,1) 的关键点数值。
func TestKeyDivergenceFormula(t *testing.T) {
	got := map[string]float64{
		"200ms/1s":  KeyDivergenceProbability(200, 1000),
		"5000ms/1s": KeyDivergenceProbability(5000, 1000),
		"500ms/1s":  KeyDivergenceProbability(500, 1000),
		"100ms/1s":  KeyDivergenceProbability(100, 1000),
		"1000ms/1s": KeyDivergenceProbability(1000, 1000),
		"0ms":       KeyDivergenceProbability(0, 1000),
		"ms键200":    KeyDivergenceProbability(200, 1),
	}
	want := map[string]float64{
		"200ms/1s": 0.2, "5000ms/1s": 1, "500ms/1s": 0.5,
		"100ms/1s": 0.1, "1000ms/1s": 1, "0ms": 0, "ms键200": 1,
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: q=%.4f， want %.4f", k, got[k], w)
		}
	}
}

// 四组分布的理论积分 Q（秒桶）：G1=0.2，G2=0.5，G3=1，G4≈0.543909。
func TestGroupTheoreticalQ(t *testing.T) {
	sc := loadTestScenario(t)
	want := map[string]float64{
		"g1-fast-200ms":        0.2,
		"g2-subsecond-uniform": 0.5,
		"g3-slow-5s":           1,
		"g4-realistic-mixture": 0.5439090909090909,
	}
	for _, g := range sc.Groups {
		q := g.Interval.TheoreticalQ(1000)
		if d := q - want[g.ID]; d > 1e-9 || d < -1e-9 {
			t.Errorf("组 %s Q=%.6f，want %.6f", g.ID, q, want[g.ID])
		}
		// 毫秒粒度下所有组 Q=1（键变化区间覆盖整个间隔支撑）。
		if qms := g.Interval.TheoreticalQ(1); qms != 1 {
			t.Errorf("组 %s 毫秒键 Q 应为 1，实际 %.4f", g.ID, qms)
		}
	}
}

// 内容指纹：同内容同指纹、行序无关、改业务字段必变。
func TestContentFingerprint(t *testing.T) {
	a := OrderSubmission{CustomerID: "C1", AddressID: "A1", Lines: []OrderLine{
		{SKU: "B", Qty: 1, PriceFen: 100, Spec: "x"},
		{SKU: "A", Qty: 2, PriceFen: 200, Spec: "y"},
	}}
	b := OrderSubmission{CustomerID: "C1", AddressID: "A1", Lines: []OrderLine{
		{SKU: "A", Qty: 2, PriceFen: 200, Spec: "y"},
		{SKU: "B", Qty: 1, PriceFen: 100, Spec: "x"},
	}}
	fa := MustContentFingerprint(a)
	fb := MustContentFingerprint(b)
	if fa != fb {
		t.Fatalf("商品行顺序不同不应改变指纹：%s != %s", fa, fb)
	}
	c := a
	c.Lines = append([]OrderLine(nil), a.Lines...)
	c.Lines[0].Qty = 9
	if MustContentFingerprint(c) == fa {
		t.Fatal("数量变化必须改变内容指纹")
	}
	d := a
	d.CustomerID = "C2"
	if MustContentFingerprint(d) == fa {
		t.Fatal("客户域不同必须改变指纹（R3 按客户隔离）")
	}
	// 指纹键在真实 Store 上对同一对点击去重。
	st := idem.New(time.Minute)
	calls := 0
	fn := func() *model.Resp { calls++; return &model.Resp{Code: 200} }
	k := ContentKey("acme", "C1", fa)
	st.Do(k, fn)
	_, hit := st.Do(k, fn)
	if !hit || calls != 1 {
		t.Fatalf("内容指纹键应去重：hit=%v calls=%d", hit, calls)
	}
}

// 场景展开与提交的 click-pairs.jsonl 必须逐字节语义一致（确定性漂移守卫）。
func TestCheckedInPairsMatchGeneration(t *testing.T) {
	root := repoRoot(t)
	sc := loadTestScenario(t)
	generated := sc.GeneratePairs()
	if len(generated) != 4000 {
		t.Fatalf("应生成 4000 对，实际 %d", len(generated))
	}
	checked, err := ReadPairsJSONL(filepath.Join(root, "analysis", "data", "click-pairs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(checked) != len(generated) {
		t.Fatalf("提交的 pairs %d 行 vs 生成 %d 行", len(checked), len(generated))
	}
	for i := range generated {
		if !reflect.DeepEqual(checked[i], generated[i]) {
			t.Fatalf("第 %d 对与生成器不一致（请运行 make recon / genclickdata）：\nchecked=%+v\ngenerated=%+v", i, checked[i], generated[i])
		}
	}
	// 题面锚点参数落在第一组/第三组首客户上。
	g1 := PairsOfGroup(generated, "g1-fast-200ms")
	g3 := PairsOfGroup(generated, "g3-slow-5s")
	if g1[0].DeltaMS != 200 || g1[0].Customer != "C-G1-0001" || g1[0].PhaseMS != 902 {
		t.Fatalf("G1 锚点异常：%+v", g1[0])
	}
	if g3[0].DeltaMS != 5000 || g3[0].Customer != "C-G3-0001" || g3[0].PhaseMS != 258 {
		t.Fatalf("G3 锚点异常：%+v", g3[0])
	}
}

// 端到端矩阵：毫秒键四组全重复、四条业务规则四组全去重；
// 秒级实验的固定种子计数 184/481/1000/558 与偏差由测试钉死。
func TestEndToEndMatrixHeadlines(t *testing.T) {
	sc := loadTestScenario(t)
	pairs := sc.GeneratePairs()
	runner := NewRunner(sc)

	// 主运行：毫秒时间戳键。
	for _, g := range sc.Groups {
		gp := PairsOfGroup(pairs, g.ID)
		cell, rows, outs, err := runner.RunCell(g, gp, TimestampMSource(sc))
		if err != nil {
			t.Fatal(err)
		}
		if cell.Non200 != 0 {
			t.Fatalf("组 %s 有非 200 响应：%d", g.ID, cell.Non200)
		}
		if cell.DuplicateSessions != 1000 || cell.CacheHits != 0 {
			t.Fatalf("组 %s 毫秒键应 1000 重复/0 命中，实际 dup=%d hits=%d", g.ID, cell.DuplicateSessions, cell.CacheHits)
		}
		if cell.OrdersCreated != 2000 || len(rows) != 2000 {
			t.Fatalf("组 %s 应建 2000 单/2000 日志行，实际 orders=%d rows=%d", g.ID, cell.OrdersCreated, len(rows))
		}
		if len(outs) != 1000 || outs[0].Click2CacheHit {
			t.Fatalf("组 %s 会话明细异常", g.ID)
		}
		recs := ReconcileOrderLog(rows, []GroupSpec{g})
		if recs[0].DuplicateSessions != 1000 || recs[0].ExtraOrders != 1000 || recs[0].Orders != 2000 {
			t.Fatalf("组 %s 日志聚簇对账异常：%+v", g.ID, recs[0])
		}
	}

	// 四条业务规则。
	for _, src := range BusinessSources() {
		for _, g := range sc.Groups {
			gp := PairsOfGroup(pairs, g.ID)
			cell, _, outs, err := runner.RunCell(g, gp, src)
			if err != nil {
				t.Fatal(err)
			}
			if cell.CacheHits != 1000 || cell.DuplicateSessions != 0 {
				t.Fatalf("%s/%s 应 1000 命中/0 重复，实际 hits=%d dup=%d", src.ID, g.ID, cell.CacheHits, cell.DuplicateSessions)
			}
			if cell.OrdersCreated != 1000 || cell.ExtraOrders != 0 || cell.Non200 != 0 {
				t.Fatalf("%s/%s 应恰好 1000 单且无额外单/无错误：orders=%d extra=%d non200=%d",
					src.ID, g.ID, cell.OrdersCreated, cell.ExtraOrders, cell.Non200)
			}
			for _, o := range outs {
				if !o.Click2CacheHit || o.Executed != 1 || len(o.OrderIDs) != 1 {
					t.Fatalf("%s/%s/%s 会话结果异常：%+v", src.ID, g.ID, o.Customer, o)
				}
			}
			if src.RuleID == "order_no" {
				if cell.NumberFetches != 1000 || cell.SubmitCalls != 2000 || cell.Requests != 3000 {
					t.Fatalf("R1/%s 取号往返计数异常：fetch=%d submit=%d req=%d",
						g.ID, cell.NumberFetches, cell.SubmitCalls, cell.Requests)
				}
				if outs[0].NumberFetchedOrderNo != FormatOrderNo(g.Code, 0) {
					t.Fatalf("取号接口返回单号与场景不一致：%s", outs[0].NumberFetchedOrderNo)
				}
			} else if cell.NumberFetches != 0 {
				t.Fatalf("%s 不应有取号调用", src.ID)
			}
		}
	}

	// 秒级粗键公式实验：固定种子数字钉死。
	sums, details := RunCoarseExperiment(sc, pairs, sc.CoarsePrecisionMS)
	pinned := map[string]int{"g1-fast-200ms": 184, "g2-subsecond-uniform": 481, "g3-slow-5s": 1000, "g4-realistic-mixture": 558}
	diverged := map[string]int{}
	for _, d := range details {
		if d.KeyDiverged {
			diverged[d.GroupID]++
		}
		if d.SecondHit == d.KeyDiverged { // 命中当且仅当键相同
			t.Fatalf("逐对不变量破坏：%s/%s", d.GroupID, d.Customer)
		}
	}
	for _, s := range sums {
		if !s.InvariantHeld {
			t.Fatalf("组 %s 不变量失败", s.GroupID)
		}
		if s.ObservedDup != pinned[s.GroupID] {
			t.Errorf("组 %s 秒键实测重复 %d，钉死值 %d（种子/生成器若有意变更，请同步 REPORT 与 out 产物）",
				s.GroupID, s.ObservedDup, pinned[s.GroupID])
		}
		if diverged[s.GroupID] != s.ObservedDup {
			t.Errorf("组 %s 键发散数 %d != Store 重复数 %d", s.GroupID, diverged[s.GroupID], s.ObservedDup)
		}
	}
}

// 秒级时间戳键在共享表里还会让不同客户同秒撞键（额外风险，报告第 2 节引用）。
func TestCoarseTimestampKeyCrossCustomerCollision(t *testing.T) {
	kA := LegacyTimestampKey("acme", 1796551200500, 1000) // C 客户 A：10:00:00.500
	kB := LegacyTimestampKey("acme", 1796551200902, 1000) // 客户 B：同一秒 .902
	if kA != kB {
		t.Fatalf("秒级时间戳键不应区分同秒不同客户：%s vs %s", kA, kB)
	}
	// 业务键带客户域，天然隔离。
	if ContentKey("acme", "C-A", "fpA") == ContentKey("acme", "C-B", "fpB") {
		t.Fatal("客户域业务键不应跨客户相等")
	}
}

// 已生成的 analysis/out/metrics.json 必须与当前引擎的头条结论一致（产物新鲜度守卫）。
func TestCommittedMetricsHeadlines(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "analysis", "out", "metrics.json"))
	if err != nil {
		t.Skipf("metrics.json 尚未生成：%v（运行 make recon）", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	mainRun := m["main_ms_run"].(map[string]any)
	ties := mainRun["ties"].(map[string]any)
	if ties["three_way_tie"] != true {
		t.Fatalf("metrics 中三方勾稽不为 true：%+v", ties)
	}
	if ties["log_duplicate_sessions"].(float64) != 4000 {
		t.Fatalf("metrics 日志重复簇应为 4000")
	}
	coarse := m["coarse_second_run"].(map[string]any)
	groups := coarse["groups"].([]any)
	wantDup := map[string]float64{"g1-fast-200ms": 184, "g2-subsecond-uniform": 481, "g3-slow-5s": 1000, "g4-realistic-mixture": 558}
	for _, gg := range groups {
		g := gg.(map[string]any)
		id := g["group_id"].(string)
		if g["observed_duplicate_sessions"].(float64) != wantDup[id] {
			t.Errorf("metrics 组 %s 重复数 %v 与钉死值 %v 不符，请重跑 make recon", id, g["observed_duplicate_sessions"], wantDup[id])
		}
	}
	params := m["parameters"].(map[string]any)
	if params["rule_count"].(float64) != 4 || params["rule_count_equals_id_count"] != true {
		t.Fatalf("规则基数参数异常：%+v", params)
	}
}
