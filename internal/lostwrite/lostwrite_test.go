package lostwrite_test

import (
	"testing"

	"gosvc/internal/lostwrite/analyze"
	"gosvc/internal/lostwrite/catalog"
	"gosvc/internal/lostwrite/cohort"
	"gosvc/internal/lostwrite/table"
)

// 证明一：不带版本的更新会丢写，且丢写数 == 并发更新重合次数 == N-1。
func TestNoVersion_LostEqualsOverlap(t *testing.T) {
	for _, n := range []int{2, 5, 20} {
		tb := table.New("product", false, table.ZeroCost(), int64(n))
		tb.Reset("r1", 0)
		r := cohort.Run(tb, cohort.ModeNoVersion, n, 0, 7)

		if r.Committed != n {
			t.Fatalf("N=%d 盲写应全部提交，实为 %d", n, r.Committed)
		}
		if r.Lost != n-1 {
			t.Fatalf("N=%d 丢写应为 %d，实为 %d", n, n-1, r.Lost)
		}
		// 行最终版本只推进 N 次中的最后一次链路：版本应为 N，但只有 1 个写真正存活。
		row, _ := tb.Snapshot("r1")
		if row.Version != int64(n) {
			t.Fatalf("N=%d 行版本应为 %d，实为 %d", n, n, row.Version)
		}

		// 分析器仅依据操作日志独立重算，结果必须与运行统计一致。
		groups := analyze.Run(tb.Log())
		var overlap, lost int
		for _, g := range groups {
			overlap += g.Overlap
			lost += g.Lost
			if g.LostOverlapDiff != 0 {
				t.Fatalf("N=%d 丢写与重合偏差应为 0，实为 %d", n, g.LostOverlapDiff)
			}
		}
		if overlap != n-1 || lost != n-1 {
			t.Fatalf("N=%d 日志重算 重合=%d 丢写=%d，均应为 %d", n, overlap, lost, n-1)
		}
	}
}

// 证明二：带版本号能挡住丢写（丢写为 0），冲突转化为重试。
func TestVersioned_BlocksLostWrite(t *testing.T) {
	for _, n := range []int{2, 5, 20} {
		tb := table.New("product", true, table.ZeroCost(), int64(n)+100)
		tb.Reset("r1", 0)
		r := cohort.Run(tb, cohort.ModeVersioned, n, 0, 11)

		if r.Lost != 0 {
			t.Fatalf("N=%d 带版本协议丢写应为 0，实为 %d", n, r.Lost)
		}
		if r.Committed != n {
			t.Fatalf("N=%d 重试后应全部提交，实提交 %d，中止 %d", n, r.Committed, r.Aborted)
		}
		if r.Conflicts == 0 {
			t.Fatalf("N=%d 并发下应至少出现一次冲突重试", n)
		}
		// 每个事务的修改最终都落库：行版本恰好被推进 N 次。
		row, _ := tb.Snapshot("r1")
		if row.Version != int64(n) {
			t.Fatalf("N=%d 行版本应推进到 %d，实为 %d（有写被吞）", n, n, row.Version)
		}

		groups := analyze.Run(tb.Log())
		for _, g := range groups {
			if g.Lost != 0 {
				t.Fatalf("N=%d 日志重算出现丢写 %d", n, g.Lost)
			}
			if g.Commits != n {
				t.Fatalf("N=%d 日志中提交数应为 %d，实为 %d", n, n, g.Commits)
			}
			if g.Conflicts != r.Conflicts {
				t.Fatalf("N=%d 日志冲突数 %d 与运行统计 %d 不符", n, g.Conflicts, r.Conflicts)
			}
		}
	}
}

// 证明三：必须带版本校验的集合恰好等于有并发编辑入口的表。
func TestMustVersionSetEqualsEditableTables(t *testing.T) {
	set := catalog.MustVersionSet()
	var editableCount int
	for _, s := range catalog.All() {
		if set[s.Table] != s.MustVersion {
			t.Fatalf("表 %s 集合命中 %v 与 MustVersion %v 不一致", s.Table, set[s.Table], s.MustVersion)
		}
		if s.MustVersion != s.Editable {
			t.Fatalf("表 %s MustVersion 必须等价于 Editable", s.Table)
		}
		if s.Editable {
			editableCount++
		}
	}
	if editableCount != 4 || len(set) != 4 {
		t.Fatalf("应有 4 张必须带版本的表，实得 %d，集合大小 %d", editableCount, len(set))
	}
	if set["op_log"] {
		t.Fatal("只追加的 op_log 不应进入必须带版本集合")
	}
}

// 对照：只追加表并发 INSERT 不产生任何重合或丢写。
func TestAppendOnlyNoLostWrite(t *testing.T) {
	tb := table.New("op_log", false, table.ZeroCost(), 3)
	r := cohort.RunInsert(tb, 20, 0)
	if r.Lost != 0 || r.Committed != 20 {
		t.Fatalf("只追加表应 20 条全成功且 0 丢写，实得 committed=%d lost=%d", r.Committed, r.Lost)
	}
	if tb.Len() != 20 {
		t.Fatalf("应存在 20 个独立新行，实为 %d", tb.Len())
	}
	groups := analyze.Run(tb.Log())
	for _, g := range groups {
		if g.Overlap != 0 || g.Lost != 0 {
			t.Fatalf("只追加表重合/丢写应恒为 0，实得 overlap=%d lost=%d", g.Overlap, g.Lost)
		}
	}
}

// 端到端：小规模配置下分析器的全部核对断言必须通过。
func TestEndToEndAuditChecks(t *testing.T) {
	aggs := runSmallExperiment(t)
	if problems := analyze.Check(aggs); len(problems) != 0 {
		t.Fatalf("端到端核对存在未通过项：%v", problems)
	}
}
