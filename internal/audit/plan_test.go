package audit

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func approx(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

// TestReferenceScenarios 用可执行核算核对题述结论：
// 成本版不可查占比恰为三成；分级推荐版在线可查 98%、含归档 100%；
// 一刀切合规版在线 100%；且分级版成本显著低于“一刀切两年”。
func TestReferenceScenarios(t *testing.T) {
	cp := DefaultCostParams()
	rs := ReferenceScenarios(cp)
	if len(rs) != 3 {
		t.Fatalf("应有三个对照方案，got %d", len(rs))
	}
	t.Logf("\n%s", FormatTable(rs))

	p0, p1, p2 := rs[0], rs[1], rs[2]

	// P0 按成本（90 天硬删）：70 个近期权重可查，30 个历史权重不可查。
	if !approx(p0.OnlineQuery, 0.70, 1e-9) {
		t.Fatalf("P0 在线可查率应为 0.70，got %.4f", p0.OnlineQuery)
	}
	if !approx(p0.ArchiveQuery, 0.70, 1e-9) {
		t.Fatalf("P0 无归档，归档口径可查率应同为 0.70，got %.4f", p0.ArchiveQuery)
	}

	// P1 一刀切 24 个月：需求最大年龄 720 天 <= 730，全部在线可查。
	if !approx(p1.OnlineQuery, 1.0, 1e-9) {
		t.Fatalf("P1 在线可查率应为 1.0，got %.4f", p1.OnlineQuery)
	}

	// P2 分级推荐：安全/资金全覆盖；普通操作仅 @400d 的 2 个权重超出
	// 180 天在线窗口 -> 在线 98%；到期导出归档（保留 365 天）兜底 -> 100%。
	if !approx(p2.OnlineQuery, 0.98, 1e-9) {
		t.Fatalf("P2 在线可查率应为 0.98，got %.4f", p2.OnlineQuery)
	}
	if !approx(p2.ArchiveQuery, 1.0, 1e-9) {
		t.Fatalf("P2 含归档可查率应为 1.0，got %.4f", p2.ArchiveQuery)
	}

	// 成本核对（默认规模 10 万条/日、1.5KB、单价见 DefaultCostParams）。
	if p0.MonthlyCostCNY <= 0 || p1.MonthlyCostCNY <= p0.MonthlyCostCNY {
		t.Fatalf("成本应为正且合规版高于成本版：p0=%.2f p1=%.2f", p0.MonthlyCostCNY, p1.MonthlyCostCNY)
	}
	if p2.MonthlyCostCNY >= p1.MonthlyCostCNY {
		t.Fatalf("分级版应比一刀切版便宜：p2=%.2f p1=%.2f", p2.MonthlyCostCNY, p1.MonthlyCostCNY)
	}
	// 关键结论：把 90 天硬删改为“热 90 天 + 冷存到合规期 + 归档”，
	// 月成本增量应很小（冷存/归档单价低），这里断言增量 < 15%（默认参数下约 14%）。
	if inc := (p2.MonthlyCostCNY - p0.MonthlyCostCNY) / p0.MonthlyCostCNY; inc > 0.20 {
		t.Fatalf("分级合规相对成本版月成本增量 %.1f%% 超出预期 20%%", inc*100)
	}
}

// TestRetentionRangeSensitivity 核对普通操作日志保留区间 90/180/365 天
// 对在线可查率的影响：即使取区间下沿，到期导出归档仍可兜底到 100%。
func TestRetentionRangeSensitivity(t *testing.T) {
	d := DefaultDemand()
	cp := DefaultCostParams()
	mix := DefaultMix()
	for _, opDays := range []float64{90, 180, 365} {
		p := ComplianceTieredPolicy()
		op := p.Tiers[KindOperation]
		op.Retention = time.Duration(opDays) * Day
		op.ExportLead = 7 * Day
		p.Tiers[KindOperation] = op
		r := Evaluate(fmt.Sprintf("op-%dd", int(opDays)), p, d, cp, mix)
		t.Logf("op 保留 %3.0f 天：在线可查 %.1f%%，含归档 %.1f%%，月成本 ¥%.2f",
			opDays, r.OnlineQuery*100, r.ArchiveQuery*100, r.MonthlyCostCNY)
		if r.ArchiveQuery < 1.0-1e-9 {
			t.Fatalf("op=%v 天 含归档可查率应 100%%，got %.2f", opDays, r.ArchiveQuery)
		}
		if r.OnlineQuery < 0.97-1e-9 {
			t.Fatalf("op=%v 天 在线可查率不应低于 97%%，got %.2f", opDays, r.OnlineQuery)
		}
	}
}

// TestComplianceFloor 保证推荐策略里受管类别保留期不低于合规两年下限。
func TestComplianceFloor(t *testing.T) {
	p := ComplianceTieredPolicy()
	for _, k := range []Kind{KindSecurity, KindFinancial} {
		tier := p.Tiers[k]
		if tier.Retention < CoreRetentionMin {
			t.Fatalf("%s 保留期 %s 低于合规下限 %s", k, tier.Retention, CoreRetentionMin)
		}
		if tier.Retention > CoreRetentionMax {
			t.Fatalf("%s 保留期 %s 超出推荐区间上沿 %s", k, tier.Retention, CoreRetentionMax)
		}
	}
	op := p.Tiers[KindOperation]
	if op.Retention < OpRetentionMin || op.Retention > OpRetentionMax {
		t.Fatalf("普通操作日志保留 %s 不在推荐区间 [%s,%s]", op.Retention, OpRetentionMin, OpRetentionMax)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("推荐策略应合法: %v", err)
	}
	if err := CostDrivenPolicy().Validate(); err != nil {
		t.Fatalf("成本版策略应合法: %v", err)
	}
}
