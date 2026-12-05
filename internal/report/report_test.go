package report

import "testing"

// independentActiveCount 在未删行上用独立循环重算，刻意不调用任何 Count* 函数。
func independentActiveCount(rows []Product, q Query) int {
	n := 0
	for _, p := range rows {
		if p.Deleted {
			continue
		}
		if q.Pred == nil || q.Pred(p) {
			n++
		}
	}
	return n
}

// independentDeletedCount 独立重算“满足谓词且已删”的行数。
func independentDeletedCount(rows []Product, q Query) int {
	n := 0
	for _, p := range rows {
		if !p.Deleted {
			continue
		}
		if q.Pred == nil || q.Pred(p) {
			n++
		}
	}
	return n
}

// 证明一：口径不一致时，差异量恒等于删除标记为真的行数。
// 对每张报表、每组删除比例同时验证恒等式 旧口径 = 统一口径 + 已删匹配行。
func TestDifferenceEqualsDeletedRows(t *testing.T) {
	ratios := []struct {
		name  string
		ratio float64
	}{
		{"一成", 0.10}, {"两成", 0.20}, {"三成", 0.30}, {"四成", 0.40},
	}
	for _, g := range ratios {
		rows := BuildDataset(g.ratio)
		wantDeleted := int(g.ratio * TotalProducts)
		if got := CountDeleted(rows); got != wantDeleted {
			t.Fatalf("%s 删除：标记为真 %d 行，期望 %d 行", g.name, got, wantDeleted)
		}
		for _, q := range Catalog() {
			old := CountOld(rows, q)
			unified := CountUnified(rows, q)
			deleted := independentDeletedCount(rows, q)

			if old-unified != deleted {
				t.Fatalf("%s 报表%s：旧口径%d − 统一口径%d = %d，不等于已删行 %d",
					g.name, q.ID, old, unified, old-unified, deleted)
			}
			// 与执行器内部实现再交叉核对一次。
			if CountDeletedMatching(rows, q) != deleted {
				t.Fatalf("%s 报表%s：已删匹配行两个实现结果不一致", g.name, q.ID)
			}
		}

		// 复现生产现象：报表两万、列表一万八，差的正好是已删的两千行。
		total := Catalog()[0]
		if g.ratio == 0.10 {
			if got := CountOld(rows, total); got != 20000 {
				t.Fatalf("一成删除下报表总数应为 20000，实为 %d", got)
			}
			if got := CountUnified(rows, total); got != 18000 {
				t.Fatalf("一成删除下列表总数应为 18000，实为 %d", got)
			}
			if got := independentDeletedCount(rows, total); got != 2000 {
				t.Fatalf("一成删除下差异应为 2000，实为 %d", got)
			}
		}
	}
}

// 证明二：统一口径后，12 张对外报表与独立基准逐条对得上，偏差全为 0。
func TestUnifiedCaliberReconciles(t *testing.T) {
	for _, g := range []struct {
		name  string
		ratio float64
	}{
		{"一成", 0.10}, {"两成", 0.20}, {"三成", 0.30}, {"四成", 0.40},
	} {
		rows := BuildDataset(g.ratio)
		for _, q := range ExternalReports() {
			ref := independentActiveCount(rows, q)
			r := Reconcile(rows, q, g.name, g.ratio, ref)
			if r.UnifiedDeviation() != 0 {
				t.Fatalf("%s 报表%s 统一口径偏差 %d 条，期望 0", g.name, q.ID, r.UnifiedDeviation())
			}
			if r.Unified != r.Reference {
				t.Fatalf("%s 报表%s：统一口径 %d ≠ 基准 %d", g.name, q.ID, r.Unified, r.Reference)
			}
		}
	}
}

// 证明三：必须带过滤的查询集合 S 恰好等于全部对外报表查询，不多不少。
func TestMandatoryFilterSet(t *testing.T) {
	s := ExternalReports()
	if len(s) != 12 {
		t.Fatalf("对外报表集合应有 12 条，实为 %d", len(s))
	}
	for _, q := range s {
		if !q.External {
			t.Fatalf("集合 S 内混入非对外查询 %s", q.ID)
		}
	}
	// 内部查询必须在集合之外，且其语义依赖删除标记，套过滤反而出错。
	var internal []Query
	for _, q := range Catalog() {
		if !q.External {
			internal = append(internal, q)
		}
	}
	if len(internal) != 2 {
		t.Fatalf("内部查询应有 2 条，实为 %d", len(internal))
	}
	rows := BuildDataset(0.10)
	audit := internal[0] // I01 软删行审计：正确答案就是已删行数 2000。
	if got := CountOld(rows, audit); got != 2000 {
		t.Fatalf("软删审计应数到 2000 行，实为 %d", got)
	}
	if got := CountUnified(rows, audit); got != 0 {
		t.Fatalf("给内部审计强套删除过滤会得到 %d，应为 0 过滤", got)
	}
}

// 证明四：四组删除比例 × 12 张报表逐条比对，对不上的写出比例、集合与条数偏差。
func TestFourGroupReconciliation(t *testing.T) {
	groups := []struct {
		name  string
		ratio float64
	}{
		{"一成", 0.10}, {"两成", 0.20}, {"三成", 0.30}, {"四成", 0.40},
	}
	var oldMismatchCount, unifiedMismatchCount int
	for _, g := range groups {
		rows := BuildDataset(g.ratio)
		for _, q := range ExternalReports() {
			ref := ReferenceOnActive(rows, q)
			r := Reconcile(rows, q, g.name, g.ratio, ref)

			// 统一口径必须零偏差；只要有一条对不上，报告比例、集合与条数偏差。
			if d := r.UnifiedDeviation(); d != 0 {
				unifiedMismatchCount++
				t.Errorf("[统一口径] 比例%.0f%% 集合S内 报表%s《%s》偏差%d条",
					g.ratio*100, q.ID, q.Name, d)
			}

			// 旧口径只要存在已删匹配行就必然对不上，偏差必须正好等于这些行。
			if r.DeletedMatch > 0 {
				if d := r.OldDeviation(); d != r.DeletedMatch {
					oldMismatchCount++
					t.Errorf("[旧口径] 比例%.0f%% 集合S内 报表%s《%s》偏差%d条，期望等于已删%d条",
						g.ratio*100, q.ID, q.Name, d, r.DeletedMatch)
				}
			} else if d := r.OldDeviation(); d != 0 {
				oldMismatchCount++
				t.Errorf("[旧口径] 比例%.0f%% 集合S内 报表%s《%s》意外偏差%d条",
					g.ratio*100, q.ID, q.Name, d)
			}
		}
	}
	if unifiedMismatchCount != 0 {
		t.Fatalf("统一口径共 %d 条对不上", unifiedMismatchCount)
	}
	// 4 组 × 12 张 = 48 次核对，每组删除行均匀散布，全部报表都应观察到旧口径偏差。
	if oldMismatchCount != 0 {
		t.Fatalf("旧口径偏差与已删行数不一致的核对有 %d 条", oldMismatchCount)
	}
}

// 证明五：统一口径会改写历史重算值，与已发布月报冲突，必须靠冻结快照隔离。
func TestHistoricalMonthlyConflict(t *testing.T) {
	rows := BuildDataset(0.10)
	total := Catalog()[0] // R01 商品总数

	published := Freeze("2026-11", total, rows, "2026-12-01T09:00:00Z")
	if published.OldValue != 20000 {
		t.Fatalf("已发布月报冻结值应为 20000，实为 %d", published.OldValue)
	}

	c := MonthlyConflict(published, rows, total)
	if c.Published != 20000 || c.Recalculated != 18000 || c.Delta != -2000 {
		t.Fatalf("冲突数据不符：发布=%d 重算=%d 差异=%d", c.Published, c.Recalculated, c.Delta)
	}

	// 修复后重算不得覆盖已发布快照，否则同一期月报出现两个矛盾数字。
	again := Freeze("2026-11", total, rows, "2026-12-01T09:00:00Z")
	if again.OldValue != published.OldValue {
		t.Fatal("冻结快照被改写，历史月报失去对账基准")
	}
}

// 数据集必须可复现：同比例两次生成结果逐行一致。
func TestDatasetDeterministic(t *testing.T) {
	for _, ratio := range []float64{0.10, 0.40} {
		a := BuildDataset(ratio)
		b := BuildDataset(ratio)
		if len(a) != len(b) {
			t.Fatalf("数据集长度不一致：%d vs %d", len(a), len(b))
		}
		for i := range a {
			if a[i] != b[i] {
				t.Fatalf("比例%.0f%% 第 %d 行两次生成不一致", ratio*100, i)
			}
		}
	}
}
