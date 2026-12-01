package main

import (
	"math"
	"testing"

	"gosvc/internal/audit"
)

// headlineScenarios 与 main 中跑的四组完全一致（配置集中在常量与字面量里）。
func headlineScenarios() []scenario {
	return []scenario{
		{Name: "A-authfirst-auditouter", AuthFirst: true, AuditOuter: true,
			LimitPerSec: perTenantPerSec, Order: "鉴权→限流", AuditPos: "最外层"},
		{Name: "B-limitfirst-auditouter", AuthFirst: false, AuditOuter: true,
			LimitPerSec: aggregatePerSec, Order: "限流→鉴权", AuditPos: "最外层"},
		{Name: "C-authfirst-auditinner", AuthFirst: true, AuditOuter: false,
			LimitPerSec: perTenantPerSec, Order: "鉴权→限流", AuditPos: "最内层"},
		{Name: "D-limitfirst-auditinner", AuthFirst: false, AuditOuter: false,
			LimitPerSec: aggregatePerSec, Order: "限流→鉴权", AuditPos: "最内层"},
	}
}

func approx(t *testing.T, got, want float64, tol float64, what string) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("%s = %.6f, want %.6f (tol %.4f)", what, got, want, tol)
	}
}

// TestHeadlineExperiment 把任务的核心数字锁成回归测试：
// 每组 20,000 请求、1,000 抽样；两种顺序总拒绝数相同（13,712）；
// 空值块只出现在“限流→鉴权 + 审计最外层”的 B 组（68.56%）；
// 回填后四列归零；计费/审计分布与校准网格的逐请求对齐一致。
func TestHeadlineExperiment(t *testing.T) {
	var results []*runResult
	byName := map[string]*runResult{}
	for _, sc := range headlineScenarios() {
		r := run(sc)
		results = append(results, r)
		byName[r.Scenario.Name] = r
	}
	if err := checkInvariants(results); err != nil {
		t.Fatalf("不变量失败: %v", err)
	}

	for name, r := range byName {
		if r.Total != 20000 {
			t.Fatalf("%s total=%d want 20000", name, r.Total)
		}
		if r.Status[200] != 6288 || r.Status[429] != 13712 || r.Rejected != 13712 {
			t.Fatalf("%s 状态分布异常: %+v rejected=%d", name, r.Status, r.Rejected)
		}
		if len(r.Samples) != 1000 {
			t.Fatalf("%s 抽样数=%d want 1000", name, len(r.Samples))
		}
	}

	a := byName["A-authfirst-auditouter"]
	b := byName["B-limitfirst-auditouter"]
	c := byName["C-authfirst-auditinner"]
	d := byName["D-limitfirst-auditinner"]

	// A：鉴权在前，外层审计所有行租户四列全满，计费四租户均匀 1572。
	for _, col := range audit.TenantAggregationColumns {
		approx(t, a.NullFull[col], 0, 1e-12, "A full null "+string(col))
		approx(t, a.NullSample[col], 0, 1e-12, "A sample null "+string(col))
	}
	for _, tn := range tenants {
		if a.BillingCost[tn] != 1572 {
			t.Fatalf("A billing[%s]=%d want 1572", tn, a.BillingCost[tn])
		}
		if a.AuditAttributed[tn] != 5000 {
			t.Fatalf("A audit[%s]=%d want 5000", tn, a.AuditAttributed[tn])
		}
	}
	if a.AuditRows != 20000 || c.AuditRows != 6288 || d.AuditRows != 6288 {
		t.Fatalf("审计行数异常 A=%d B=%d C=%d D=%d", a.AuditRows, b.AuditRows, c.AuditRows, d.AuditRows)
	}
	if c.Coverage < 0.3143 || c.Coverage > 0.3145 {
		t.Fatalf("C 覆盖率=%v want 0.3144", c.Coverage)
	}

	// B：限流在前，13,712 条 429 行四个租户列全 NULL（全量 68.56%）；
	// 千条确定性抽样里 702 条为空（70.20%），样本偏差 +1.64pp。
	for _, col := range audit.TenantAggregationColumns {
		approx(t, b.NullFull[col], 0.6856, 1e-9, "B full null "+string(col))
		approx(t, b.NullSample[col], 0.702, 1e-9, "B sample null "+string(col))
		approx(t, b.NullDeviation[col], 1.64, 1e-9, "B deviation pp "+string(col))
		if b.NullAfterCount[col] != 0 {
			t.Fatalf("B 回填后 %s 空值数=%d", col, b.NullAfterCount[col])
		}
	}
	if b.BackfillFilled != 13712 {
		t.Fatalf("B 回填行数=%d want 13712", b.BackfillFilled)
	}
	wantBilling := map[string]int{"acme": 5000, "globex": 1260, "initech": 14, "umbrella": 14}
	for tn, want := range wantBilling {
		if b.BillingCost[tn] != want {
			t.Fatalf("B billing[%s]=%d want %d", tn, b.BillingCost[tn], want)
		}
		if b.AuditAttributed[tn] != want {
			t.Fatalf("B attributed[%s]=%d want %d", tn, b.AuditAttributed[tn], want)
		}
	}

	// 回填后 B 的按租户聚合应还原真实调度租户分布：每租户 5000 行。
	bf := map[string]int{}
	for _, roll := range b.BackfillRollup {
		if roll.TenantID == "" {
			t.Fatal("回填后聚合仍有空租户桶")
		}
		bf[roll.TenantID] += roll.Requests
	}
	for _, tn := range tenants {
		if bf[tn] != 5000 {
			t.Fatalf("B 回填后 rollup[%s]=%d want 5000", tn, bf[tn])
		}
	}
}
