package crossreport

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCatalogShapeAndAggregationSetCardinality(t *testing.T) {
	reports := ReportCatalog()
	if len(reports) != 8 {
		t.Fatalf("报表数 = %d,  want 8", len(reports))
	}
	s := AggregationSet(reports)
	if len(s) != 5 {
		t.Fatalf("|S| = %d, want 5", len(s))
	}
	var cross int
	for _, r := range reports {
		if r.CrossDB() {
			cross++
		}
	}
	if cross != len(s) {
		t.Fatalf("跨库报表数 %d != |S| %d", cross, len(s))
	}
	want := map[string]bool{"R04": true, "R05": true, "R06": true, "R07": true, "R08": true}
	for _, r := range s {
		if !want[r.ID] {
			t.Errorf("S 含意外报表 %s", r.ID)
		}
	}
	// 三张单库报表是边界对照，必须排除在 S 外。
	for _, id := range []string{"R01", "R02", "R03"} {
		r, ok := ReportByID(reports, id)
		if !ok || r.InAggSet() {
			t.Errorf("%s 应为单库且不在 S", id)
		}
	}
	// 语义库宽与组别前缀一致。
	for _, r := range s {
		if r.SemanticGroupK != len(r.Assocs) {
			t.Errorf("%s 语义组 K=%d 与关联库数 %d 不一致", r.ID, r.SemanticGroupK, len(r.Assocs))
		}
		if len(r.Assocs) > 5 {
			t.Errorf("%s 关联库数越界", r.ID)
		}
	}
	if got := AggSetIDs(reports); len(got) != 5 || got[0] != "R04" || got[4] != "R08" {
		t.Fatalf("AggSetIDs = %v", got)
	}
}

func TestDatasetShapeAndHeavyAnchors(t *testing.T) {
	ds := BuildDataset()
	if len(ds.Records) != 112 {
		t.Fatalf("慢日志记录 = %d, want 112", len(ds.Records))
	}
	counts := map[int]int{}
	seen := map[string]bool{}
	for _, r := range ds.Records {
		counts[r.GroupK]++
		if r.ElapsedMS < SlowThresholdMS {
			t.Errorf("记录 %s elapsed=%d 低于慢阈值 %d", r.QueryID, r.ElapsedMS, SlowThresholdMS)
		}
		if seen[r.QueryID] {
			t.Errorf("QueryID 重复: %s", r.QueryID)
		}
		seen[r.QueryID] = true
		// 分支库必须是该组名册前缀的第 j 个。
		roster := Roster(r.GroupK)
		if r.DBID != roster[r.Branch-1] {
			t.Errorf("%s 的 DB=%s 与名册不符", r.QueryID, r.DBID)
		}
	}
	if counts[2] != 16 || counts[3] != 24 || counts[4] != 32 || counts[5] != 40 {
		t.Fatalf("分组计数 = %v", counts)
	}
	anchors := map[string]int{
		BranchKey(3, "R06", 3): 1180,
		BranchKey(4, "R07", 3): 1090,
		BranchKey(4, "R07", 4): 1020,
		BranchKey(5, "R08", 5): 1240,
		BranchKey(2, "R04", 2): 860,
	}
	for key, wantMS := range anchors {
		rec := ds.Index[key]
		if rec == nil {
			t.Fatalf("缺少锚点记录 %s", key)
		}
		if rec.ElapsedMS != wantMS {
			t.Errorf("%s elapsed = %d, want %d", key, rec.ElapsedMS, wantMS)
		}
	}
}

// ledgerBasis 复刻 RunCell 的账本口径，供测试断言超时集合。
func ledgerBasis(ds *Dataset, k int, rid string, mode Mode) (sum, max int) {
	for _, r := range ds.RecordsForCell(k, rid) {
		sum += r.ElapsedMS
		if r.ElapsedMS > max {
			max = r.ElapsedMS
		}
	}
	return
}

func TestTimeoutAnchorSet(t *testing.T) {
	ds := BuildDataset()
	D := ReportDeadlineMS
	// 题面核心锚点：G3/R06（交易+库存+会员三库报表）串行必超时。
	if sum, _ := ledgerBasis(ds, 3, "R06", ModeSerial); sum <= D {
		t.Errorf("G3/R06 串行 Σ=%d 应越过 D=%d", sum, D)
	}
	// G4/R07、G5/R08 串行必超时且偏差递增。
	s47, _ := ledgerBasis(ds, 4, "R07", ModeSerial)
	s58, _ := ledgerBasis(ds, 5, "R08", ModeSerial)
	if s47 <= D || s58 <= D || s58 <= s47 {
		t.Errorf("锚点超时序列异常: G4/R07=%d G5/R08=%d D=%d", s47, s58, D)
	}
	// K=2 两个 S 锚点串行不超时（库数少的对照）。
	for _, rid := range []string{"R04", "R05"} {
		if sum, _ := ledgerBasis(ds, 2, rid, ModeSerial); sum > D {
			t.Errorf("G2/%s 串行 Σ=%d 不应超时", rid, sum)
		}
	}
	// 所有格子的并行口径=最慢一路，最大值 1240 < D，并行零超时。
	for _, k := range GroupKs {
		for _, r := range ReportCatalog() {
			_, mx := ledgerBasis(ds, k, r.ID, ModeParallel)
			if mx > D {
				t.Errorf("G%d/%s 并行 max=%d 越过 D=%d", k, r.ID, mx, D)
			}
		}
	}
}

func TestSerialCellLedgerAndPeak(t *testing.T) {
	lab := NewLab()
	// Noop 睡眠只验证账本/连接/超时分类；墙钟对账由 cmd/crosslab 的 RealSleeper 主运行 + C05 断言负责。
	rn := NewRunner(NoopSleeper{}, lab.Ev, DefaultPoolCap, AggPoolCap)
	recs := lab.DS.RecordsForCell(3, "R06")
	rep, _ := ReportByID(lab.Reports, "R06")
	c := rn.RunCell(context.Background(), recs, rep, ModeSerial, CellOpts{
		Experiment: "test", DeadlineMS: ReportDeadlineMS, ResetMeter: true,
	})
	if c.LogSumMS != 1180+recs[0].ElapsedMS+recs[1].ElapsedMS {
		t.Fatalf("LogSum=%d", c.LogSumMS)
	}
	if c.BasisMS != float64(c.LogSumMS) {
		t.Fatalf("serial basis 应为 Σ")
	}
	if c.MeasuredMS > 50 {
		t.Errorf("Noop 执行实测墙钟 %.2fms 应只有调度/拼接开销", c.MeasuredMS)
	}
	if c.PeakConnsTotal != 1 {
		t.Errorf("串行峰值连接=%d, want 1", c.PeakConnsTotal)
	}
	if !c.TimedOut || c.OverrunMS <= 0 {
		t.Errorf("G3/R06 应判超时且有正偏差: timed_out=%v overrun=%.1f", c.TimedOut, c.OverrunMS)
	}
	if c.StitchChecksum == "" || c.JoinedRows == 0 {
		t.Fatalf("拼接结果缺失: %+v", c)
	}
}

func TestParallelCellTakesMaxAndPeakK(t *testing.T) {
	lab := NewLab()
	// 缩放睡眠保留真实 goroutine 重叠，把墙钟压到毫秒级。
	rn := NewRunner(ScaleSleeper{Scale: 0.05}, lab.Ev, DefaultPoolCap, AggPoolCap)
	recs := lab.DS.RecordsForCell(5, "R08")
	rep, _ := ReportByID(lab.Reports, "R08")
	c := rn.RunCell(context.Background(), recs, rep, ModeParallel, CellOpts{
		Experiment: "test", DeadlineMS: ReportDeadlineMS, ResetMeter: true,
	})
	if c.LogMaxMS != 1240 || c.BasisMS != 1240 {
		t.Fatalf("并行 basis=%v logMax=%d want 1240", c.BasisMS, c.LogMaxMS)
	}
	if c.PeakConnsTotal != 5 {
		t.Errorf("并行峰值连接=%d, want 5（K=5 路同时在飞）", c.PeakConnsTotal)
	}
	if c.TimedOut {
		t.Errorf("并行 max=1240 < D=1500 不应超时")
	}
	// 与串行同数据的校验和必须一致。
	srn := NewRunner(NoopSleeper{}, lab.Ev, DefaultPoolCap, AggPoolCap)
	sc := srn.RunCell(context.Background(), recs, rep, ModeSerial, CellOpts{Experiment: "test"})
	if sc.StitchChecksum != c.StitchChecksum {
		t.Errorf("串行/并行校验和不一致: %s vs %s", sc.StitchChecksum, c.StitchChecksum)
	}
}

func TestAggCellUsesOneAppConnection(t *testing.T) {
	lab := NewLab()
	// 缩放睡眠让层内 K 路分支真实重叠，才能观测到 DB 侧峰值=K。
	rn := NewRunner(ScaleSleeper{Scale: 0.05}, lab.Ev, DefaultPoolCap, AggPoolCap)
	rep, _ := ReportByID(lab.Reports, "R08")
	recs := lab.DS.RecordsForCell(5, "R08")
	c := rn.RunCell(context.Background(), recs, rep, ModeAgg, CellOpts{Experiment: "test", ResetMeter: true})
	if c.AppAggPeak != 1 {
		t.Errorf("聚合层应用侧峰值连接=%d, want 1", c.AppAggPeak)
	}
	if c.PeakConnsTotal != 5 {
		t.Errorf("聚合层内部 DB 峰值=%d, want 5", c.PeakConnsTotal)
	}
}

func TestStressAmplificationPeaks(t *testing.T) {
	lab := &Lab{DS: BuildDataset(), Reports: ReportCatalog(), Ev: NewEventLog(), Sleeper: ScaleSleeper{Scale: 0.05}}
	s1 := lab.RunStress(StressConfig{
		Name: "t-serial", K: 5, ReportID: "R08", Concurrency: 8,
		PoolCapPerDB: 16, Mode: ModeSerial,
	})
	if s1.PeakTotalConns != 8 {
		t.Errorf("串行 C=8 峰值=%d, want 8", s1.PeakTotalConns)
	}
	s2 := lab.RunStress(StressConfig{
		Name: "t-parallel", K: 5, ReportID: "R08", Concurrency: 8,
		PoolCapPerDB: 16, Mode: ModeParallel,
	})
	if s2.PeakTotalConns != 40 {
		t.Errorf("并行 C=8,K=5 峰值=%d, want 40", s2.PeakTotalConns)
	}
}

func TestPoolAcquireTimeout(t *testing.T) {
	ev := NewEventLog()
	p := NewPool(DBTrade, 2, ev)
	c1, err := p.Acquire(context.Background(), "test", "serial", "R01")
	if err != nil {
		t.Fatal(err)
	}
	c2, err := p.Acquire(context.Background(), "test", "serial", "R01")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err = p.Acquire(ctx, "test", "parallel", "R08")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("池满借连接应 DeadlineExceeded, got %v", err)
	}
	c1.Release()
	c2.Release()
}

func TestStitchDeterministic(t *testing.T) {
	ds := BuildDataset()
	recs := ds.RecordsForCell(5, "R08")
	a := Stitch(recs)
	b := Stitch(recs)
	if a.Checksum != b.Checksum {
		t.Fatal("同一记录两次拼接校验和不稳定")
	}
	if len(a.Top) == 0 || a.JoinedRows == 0 {
		t.Fatal("拼接结果为空")
	}
	for i := 1; i < len(a.Top); i++ {
		if a.Top[i-1].Value < a.Top[i].Value {
			t.Fatal("Top 未按指标降序")
		}
	}
}

func TestSlowLogRenderContainsAllQueries(t *testing.T) {
	log := RenderSlowLog(BuildDataset().Records)
	for _, qid := range []string{"Q-G2-R04-B2", "Q-G3-R06-B3", "Q-G5-R08-B5"} {
		if !strings.Contains(log, qid) {
			t.Errorf("慢日志缺少 %s", qid)
		}
	}
}
