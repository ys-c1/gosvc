package reconcile

import (
	"testing"
	"time"
)

// TestSnapshotProofInvariants 固化第一阶段证明的全部命题。
func TestSnapshotProofInvariants(t *testing.T) {
	p := RunProof()
	if !p.Pass {
		for _, a := range p.Assertions {
			if !a.Pass {
				t.Errorf("断言失败: %s (want %s, got %s)", a.Name, a.Want, a.Got)
			}
		}
		t.Fatal("RunProof 存在失败断言")
	}

	// 题述三笔事故。
	if p.Incident.ObservedGap != 3 {
		t.Fatalf("事故差异应为 3，实际 %d", p.Incident.ObservedGap)
	}
	if p.Incident.LedgerDelta != 3 {
		t.Fatalf("台账区间笔数应为 3，实际 %d", p.Incident.LedgerDelta)
	}
	if p.Incident.CounterfactualGap != 0 {
		t.Fatalf("提前钉住 RR 快照的反事实差值应为 0，实际 %d", p.Incident.CounterfactualGap)
	}

	// 核心命题：RC/RR 快照差 == 期间提交笔数。
	c := p.Contrast
	if c.CrossLevelGap != int64(c.K) || c.LedgerDelta != int64(c.K) {
		t.Fatalf("快照差 %d / 台账 %d 不等于 K=%d", c.CrossLevelGap, c.LedgerDelta, c.K)
	}
	if c.RRDelta != 0 {
		t.Fatalf("RR 事务内重读增量应为 0，实际 %d", c.RRDelta)
	}
	if c.RCDelta != int64(c.K) {
		t.Fatalf("RC 重读增量应为 %d，实际 %d", c.K, c.RCDelta)
	}

	// 查询集合演示。
	if p.SetDemo.RCSpread != 2 || p.SetDemo.RCHeadlineDiff != 2 {
		t.Fatalf("RC 集合散布/差应为 2，实际 spread=%d diff=%d",
			p.SetDemo.RCSpread, p.SetDemo.RCHeadlineDiff)
	}
	if p.SetDemo.RRPinnedSpread != 0 || p.SetDemo.RRPinnedHeadline != 0 {
		t.Fatalf("RR 钉住集合应为 0 散布/0 差，实际 spread=%d diff=%d",
			p.SetDemo.RRPinnedSpread, p.SetDemo.RRPinnedHeadline)
	}
}

// TestStoreSnapshotSemantics 直接验证存储层的快照规则。
func TestStoreSnapshotSemantics(t *testing.T) {
	s := NewStore(10)
	base := s.LatestSnapshot()
	if got := s.Count(base); got != 10 {
		t.Fatalf("基数计数应为 10，实际 %d", got)
	}
	s.InsertAndCommit(1)
	s.InsertAndCommit(2)

	old := Snapshot{CSN: base.CSN}
	if got := s.Count(old); got != 10 {
		t.Fatalf("旧快照应只见 10 笔，实际 %d", got)
	}
	if got := s.Count(s.LatestSnapshot()); got != 12 {
		t.Fatalf("最新快照应见 12 笔，实际 %d", got)
	}
	if n := s.CommitsBetween(base.CSN, s.LatestSnapshot().CSN); n != 2 {
		t.Fatalf("区间台账笔数应为 2，实际 %d", n)
	}

	// RR 事务钉住后，外部提交不影响事务内重读。
	rr := s.Begin(RepeatableRead)
	before, snap := rr.Count()
	s.InsertAndCommit(3)
	after, snap2 := rr.Count()
	if before != 12 || after != 12 || snap.CSN != snap2.CSN {
		t.Fatalf("RR 快照应钉住: before=%d@%d after=%d@%d", before, snap.CSN, after, snap2.CSN)
	}

	// RC 事务每次读推进到最新（此前 RR 段已插入 1 笔，当前总数 13、CSN=13）。
	rc := s.Begin(ReadCommitted)
	rcBefore, rcS0 := rc.Count()
	s.InsertAndCommit(4)
	rcAfter, rcS1 := rc.Count()
	if rcBefore != 13 || rcAfter != 14 || rcS1.CSN != rcS0.CSN+1 {
		t.Fatalf("RC 应逐语句推进: before=%d@%d after=%d@%d",
			rcBefore, rcS0.CSN, rcAfter, rcS1.CSN)
	}

	// 第 2 页在基数 10 时应为空（OFFSET 20）；有 13 笔后仍为空。
	if page := s.Page(s.LatestSnapshot(), ListPage, PageSize); len(page) != 0 {
		t.Fatalf("13 笔时第 2 页(OFFSET 20)应为空，实际 %d 行", len(page))
	}
}

// TestMatrixSmoke 用极短时长跑通四组矩阵，核对不变量。
func TestMatrixSmoke(t *testing.T) {
	cfg := Config{
		CellDuration:  250 * time.Millisecond,
		EpisodeGap:    30 * time.Millisecond,
		MinDelay:      5 * time.Millisecond,
		MaxDelay:      20 * time.Millisecond,
		ExportStepMin: time.Millisecond,
		ExportStepMax: 3 * time.Millisecond,
		Seed:          42,
	}
	m := RunMatrix(cfg)
	if len(m.Cells) != 4 {
		t.Fatalf("应有 4 个分组，实际 %d", len(m.Cells))
	}
	if !m.Pass {
		for _, mm := range m.Mismatches {
			t.Errorf("核对偏差: cell=%d rate=%.0f iso=%s ep=%d dev=%d",
				mm.Cell, mm.RatePerSec, mm.Isolation, mm.Episode, mm.Deviation)
		}
		if !m.PinnedPass {
			t.Error("RR 钉住集合对照出现坏轮")
		}
	}
	for _, c := range m.Cells {
		if c.Episodes == 0 {
			t.Errorf("G%d 没有产生任何轮次", c.Cell+1)
		}
		if c.MismatchEpisodes != 0 || c.MaxAbsDeviation != 0 {
			t.Errorf("G%d 台账核对应全部偏差 0，实际不符轮=%d 最大偏差=%d",
				c.Cell+1, c.MismatchEpisodes, c.MaxAbsDeviation)
		}
		if c.PinnedBadRounds != 0 {
			t.Errorf("G%d RR 钉住坏轮=%d", c.Cell+1, c.PinnedBadRounds)
		}
	}
}
