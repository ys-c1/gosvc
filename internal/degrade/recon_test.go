package degrade

import (
	"math"
	"testing"
	"time"
)

// TestReconMatchesExact 业务对账（确定性事件逐条判定）必须收敛到精确式
// p = 1-e^{-λA}，而不是题目的一阶式。对 λA < 0.5 的条目两者皆可；
// 对 λA ≥ 1 的条目线性式已越出 [0,1]，只有精确式能对上。
func TestReconMatchesExact(t *testing.T) {
	w := Window{Duration: 7 * 24 * time.Hour, Reads: 20_000, Seeds: 128, Seed: 20261206}
	r := RunRecon(w, DefaultAges())
	checked, skipped := 0, 0
	for _, g := range r.Groups {
		for _, row := range g.Interfaces {
			if row.PredShare <= 0.001 {
				// 期望旧值条数 < 2500 的条目对账涨落相对更大，跳过。
				skipped++
				continue
			}
			rel := math.Abs(row.ExactDev)
			if rel > 0.03 {
				t.Fatalf("%s 对账占比 %.5f 与精确式 %.5f 偏差 %.2f%%（应 <3%%）",
					row.InterfaceID, row.ReconShare, row.PredShare, rel*100)
			}
			checked++
		}
	}
	if checked < 15 {
		t.Fatalf("只校验了 %d 条（跳过 %d 条），样本不足", checked, skipped)
	}
}

// TestLinearHoldsOnlyOnSmallLambdaA 一阶式 ε_lin=λA 的适用边界。
// 相对偏差 (λA-p)/p 只依赖 λA 本身：
//
//	λA ≤ 0.1 → 偏差 < 5%
//	λA = 0.5 → 偏差约 39%
//	λA = 1   → 偏差约 63%（线性式给出 100% 概率）
//	λA > 1   → 线性式 > 100%，已经不是概率
//
// 所以“错误率 = 变化率 × 缓存年龄”只在 λA 很小的新鲜窗口成立；对 1m 以上的
// 缓存年龄和秒级变化的数据（λ=1/min 的库存），它系统性低估，对 10m 以上
// 直接越界。对账必须分档比较，不能只比一个总数。
func TestLinearHoldsOnlyOnSmallLambdaA(t *testing.T) {
	r := RunRecon(DefaultWindow(), DefaultAges())
	tiers := map[string]struct{ in, bad, over int }{}
	var totalIn, totalDomain, totalOver int
	for _, g := range r.Groups {
		for _, row := range g.Interfaces {
			if row.LinShare <= 0 {
				continue
			}
			totalIn++
			var tier string
			switch {
			case row.LinShare <= 0.1:
				tier = "λA≤0.1"
				if math.Abs(row.ShareDev) > 0.05 {
					t.Fatalf("%s@%s λA=%.3f 应在一阶式精度内，偏差却 %+.2f%%",
						row.InterfaceID, row.Age, row.LinShare, row.ShareDev*100)
				}
			case row.LinShare <= 1:
				tier = "0.1<λA≤1"
			default:
				tier = "λA>1"
				totalOver++
				if row.ReconShare >= 0.99999 {
					tier = "λA>1 且精确≈100%"
				}
			}
			if row.DomainBreak {
				totalDomain++
			}
			tt := tiers[tier]
			tt.in++
			if row.ShareDev < -0.05 {
				tt.bad++
			}
			if row.LinShare > 1 {
				tt.over++
			}
			tiers[tier] = tt
		}
	}
	if totalIn == 0 {
		t.Fatal("没有定义域内的条目")
	}
	// 越界条目来自 inventory(10/30/60m)、price(30/60m)、order_status(60m)，
	// 再加 inventory@1m 的 λA=1 恰好不越界但已严重低估。
	if totalDomain != 6 {
		t.Fatalf("4 组年龄中线性式越界条目应为 0+1+2+3=6，实为 %d", totalDomain)
	}
	t.Logf("分档：%+v", tiers)
}

// TestFourAgeGroupsAndSets 四组年龄各自的对账必须使用各自的合法集合，
// 且集合大小随年龄变化：1m→6、10m→6、30m→5、60m→3。
func TestFourAgeGroupsAndSets(t *testing.T) {
	r := RunRecon(DefaultWindow(), DefaultAges())
	if len(r.Groups) != 4 {
		t.Fatalf("应有 4 组年龄，实为 %d", len(r.Groups))
	}
	want := map[string]int{"1m": 6, "10m": 6, "30m": 5, "60m": 3}
	for _, g := range r.Groups {
		if g.SetSize != want[g.AgeHuman] {
			t.Fatalf("%s 集合大小应为 %d，实为 %d（%v）", g.AgeHuman, want[g.AgeHuman], g.SetSize, g.Set.IDs)
		}
		if len(g.Violations) != 0 {
			t.Fatalf("%s 集合应合法：%v", g.AgeHuman, g.Violations)
		}
		// 集合成员与接口行里的 in_set 标记必须一致。
		for _, row := range g.Interfaces {
			if row.InSet != g.Set.Contains(row.InterfaceID) {
				t.Fatalf("%s/%s in_set 与集合不一致", g.AgeHuman, row.InterfaceID)
			}
		}
	}
}

// TestAccidentConfigDeviation 复现事故：30m 集合里多放一个价格接口。
// 输出该集合的违规条目（年龄 30m、接口 price、按 λA 越界）。
func TestAccidentConfigDeviation(t *testing.T) {
	s := EligibleSet(30 * time.Minute).Add("price")
	vs := Validate(s)
	if len(vs) != 1 || vs[0].InterfaceID != "price" || vs[0].Kind != ViolationTolerance {
		t.Fatalf("事故配置应恰有 price/tolerance 一条违规，实为 %+v", vs)
	}
}
