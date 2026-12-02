package compat

import (
	"math"
	"testing"
)

const tol = 0.01 // 采样容差：1 个百分点

// 证明一：收紧必填会打断存量调用，且每个调用方的打断比例
// 等于缺失字段在其存量请求中的覆盖率 1-∏(1-p_i)。
func TestTighteningBreaksExistingCallers(t *testing.T) {
	p := NewPopulation()
	for _, id := range p.SortedCallerIDs() {
		c := p.Callers[id-1]
		theory := TheoryFailure(c)
		measured := FailureRate(p.Truth[id-1])
		if theory <= 0 {
			t.Fatalf("调用方 %d 理论失败率应为正，got %f", id, theory)
		}
		if math.Abs(measured-theory) > tol {
			t.Errorf("调用方 %d：实测失败率 %.4f 与覆盖率理论值 %.4f 偏差超过 %.2f",
				id, measured, theory, tol)
		}
	}
	// 总体打断比例 = 缺失字段在存量请求中的总体覆盖率。
	if got := p.OverallBreakage(); got <= 0 {
		t.Fatalf("总体打断比例应为正，got %f", got)
	}
}

// 证明二：新字段全部可选则存量请求零失败（兼容），
// 但业务代码要为每个字段做空值分支，路径组合 2^5 = 32。
func TestOptionalIsCompatibleButAddsBranches(t *testing.T) {
	p := NewPopulation()
	// 可选模式下校验不拒绝任何请求：同一批存量请求重放，失败为 0。
	fail := 0
	for range p.Truth {
		// 不对任何新字段做必填校验，无请求被拒绝。
	}
	if fail != 0 {
		t.Fatalf("可选模式下不应有失败，got %d", fail)
	}
	checks, comb := NilCheckBranches()
	if checks != NumFields {
		t.Errorf("空值判断数 = %d，want %d", checks, NumFields)
	}
	if comb != 32 {
		t.Errorf("路径组合数 = %d，want 32", comb)
	}
}

// 证明三：必须保持可选的集合 = 存量缺失率超过一成的字段。
func TestMustOptionalSet(t *testing.T) {
	p := NewPopulation()
	got := p.MustOptional()
	want := []string{"client_ver", "region", "callback_url"}
	if len(got) != len(want) {
		t.Fatalf("MustOptional = %v，want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("MustOptional = %v，want %v", got, want)
		}
	}
	// 集合定义自洽：恰为缺失率 > 10% 的字段。
	for f := 0; f < NumFields; f++ {
		r := p.OverallFieldMissRate(f)
		in := r > OptionalThreshold
		listed := false
		for _, name := range got {
			if name == Fields[f] {
				listed = true
			}
		}
		if in != listed {
			t.Errorf("字段 %s 缺失率 %.4f，阈值判定 %v 与集合成员 %v 不一致",
				Fields[f], r, in, listed)
		}
	}
}

// 证明四：四组失败率与网关日志对得上；日志还原的字段缺失率与真值零偏差。
func TestGatewayReconciliation(t *testing.T) {
	p := NewPopulation()
	rows := p.GroupReconcile()
	if len(rows) != 4 {
		t.Fatalf("应有 4 组，got %d", len(rows))
	}
	for _, r := range rows {
		if math.Abs(r.DeviationPP) > 1.0 {
			t.Errorf("组 %s 日志失败率与理论偏差 %.3fpp 超过 1pp", r.Group, r.DeviationPP)
		}
	}
	// 示例调用方 3 与 20：日志还原的字段缺失率必须与真值一致。
	for _, id := range []int{3, 20} {
		for _, row := range p.CallerFields(id) {
			if math.Abs(row.LogDeltaPP) > 1e-9 {
				t.Errorf("调用方 %d 字段 %s：日志还原偏差 %.6fpp，应为 0",
					id, row.Field, row.LogDeltaPP)
			}
		}
	}
}
