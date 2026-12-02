package lostwrite_test

import (
	"testing"

	"gosvc/internal/lostwrite/analyze"
	"gosvc/internal/lostwrite/cohort"
	"gosvc/internal/lostwrite/table"
)

// 回归：同一张表连续跑不同并发度时，Reset 必须清空上一轮日志，
// 否则 N=2 组会被 N=20 组的历史提交污染，重算出虚高的丢写数。
func TestResetClearsLogAcrossConcurrency(t *testing.T) {
	tb := table.New("product", false, table.ZeroCost(), 5)

	tb.Reset("r1", 0)
	cohort.Run(tb, cohort.ModeNoVersion, 20, 0, 5)
	if len(tb.Log()) == 0 {
		t.Fatal("首轮实验应产生日志")
	}

	tb.Reset("r1", 0)
	cohort.Run(tb, cohort.ModeNoVersion, 2, 1, 5)
	groups := analyze.Run(tb.Log())
	for _, g := range groups {
		if g.Key.Concurrency != 2 {
			t.Fatalf("Reset 后日志中混入了其他并发度的记录：%+v", g.Key)
		}
		if g.Commits != 2 || g.Overlap != 1 || g.Lost != 1 {
			t.Fatalf("N=2 组应为 2 提交/1 重合/1 丢写，实得 %+v", *g)
		}
		if g.FlaggedLost != 1 {
			t.Fatalf("首个提交者不应被标记丢写，自报丢写应为 1，实为 %d", g.FlaggedLost)
		}
	}
}

// 回归：盲写的首个提交者基于当前最新版本，不构成丢写。
func TestFirstBlindCommitIsNotLost(t *testing.T) {
	tb := table.New("product", false, table.ZeroCost(), 9)
	tb.Reset("r1", 0)
	r := cohort.Run(tb, cohort.ModeNoVersion, 2, 0, 9)
	if r.Lost != 1 {
		t.Fatalf("N=2 应恰好 1 次丢写（第二个提交覆盖第一个），实为 %d", r.Lost)
	}
	var flagged int
	for _, op := range tb.Log() {
		if op.OpType == "update" && op.Lost {
			flagged++
		}
	}
	if flagged != 1 {
		t.Fatalf("日志中丢写标记应为 1，实为 %d", flagged)
	}
}

// 回归：读耗时采样在锁外并发调用 RNG 不得触发数据竞争（由 -race 兜底）。
func TestConcurrentRNGNoRace(t *testing.T) {
	tb := table.New("product", true, table.DefaultCost(), 1)
	tb.Reset("r1", 0)
	r := cohort.Run(tb, cohort.ModeVersioned, 20, 0, 1)
	if r.Committed != 20 {
		t.Fatalf("20 个事务最终应全部提交，实为 %d", r.Committed)
	}
}
