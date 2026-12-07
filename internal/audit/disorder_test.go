package audit

import (
	"path/filepath"
	"testing"
	"time"
)

// 带序号版在任何仿真参数下都必须零错序——这是审计必须带单调序号的可证明性质。
func TestWithSeqNeverDisordered(t *testing.T) {
	cfgs := []SimConfig{
		DefaultSimConfig(),
		{Entities: 10, EventsPerEntity: 30, JitterTicks: 5, Tick: time.Millisecond, Burst: 8, Seed: 1},
		{Entities: 50, EventsPerEntity: 200, JitterTicks: 0, Tick: time.Microsecond, Burst: 16, Seed: 2},
		{Entities: 100, EventsPerEntity: 50, JitterTicks: 10, Tick: time.Nanosecond, Burst: 2, Seed: 3},
	}
	for i, cfg := range cfgs {
		rep := Compare(cfg)
		if rep.WithSeq.InversionPairs != 0 || rep.WithSeq.AffectedRows != 0 {
			t.Fatalf("cfg#%d 带序号版出现错序：%+v", i, rep.WithSeq)
		}
		// 时间戳严格单调（零抖动）且落库保序时，无序号版碰巧不乱；
		// 只要时间戳失真（抖动/打平），它就必然出现逆序。
		if cfg.JitterTicks > 0 {
			if rep.NoSeq.InversionPairs == 0 {
				t.Fatalf("cfg#%d 无序号版应观测到错序，实际为 0", i)
			}
		}
	}
}

func TestDefaultSimReportNumbers(t *testing.T) {
	rep := Compare(DefaultSimConfig())
	if rep.TotalRows != 200*120 {
		t.Fatalf("总行数不对：%d", rep.TotalRows)
	}
	// 无序号版：按时间戳排序相对真实顺序出现可观的错序。
	if rep.NoSeq.PairRate <= 0 || rep.NoSeq.PairRate >= 0.5 {
		t.Fatalf("无序号逆序对占比超出合理区间：%.4f", rep.NoSeq.PairRate)
	}
	t.Logf("无序号：逆序对=%d/%d (%.2f%%)，受影响行=%d/%d (%.2f%%)",
		rep.NoSeq.InversionPairs, rep.NoSeq.TotalPairs,
		100*rep.NoSeq.PairRate,
		rep.NoSeq.AffectedRows, rep.TotalRows, 100*rep.NoSeq.RowRate)
	t.Logf("带序号：逆序对=%d，受影响行=%d",
		rep.WithSeq.InversionPairs, rep.WithSeq.AffectedRows)
}

// 无并发突发时，时间戳抖动单独也会制造错序——证明光靠时间戳不够。
func TestClockJitterAloneDisorders(t *testing.T) {
	cfg := SimConfig{Entities: 5, EventsPerEntity: 40, JitterTicks: 3,
		Tick: time.Millisecond, Burst: 1, Seed: 7}
	rep := Compare(cfg)
	if rep.NoSeq.InversionPairs == 0 {
		t.Fatal("仅时钟抖动就应产生逆序对")
	}
	if rep.WithSeq.InversionPairs != 0 {
		t.Fatal("带序号版不应有错序")
	}
}

// 导出的无序号 CSV 经 LoadCSV 读回：缺序号行能被 CountAmbiguous 识别。
func TestCSVRoundTripAndAmbiguousCount(t *testing.T) {
	dir := t.TempDir()
	rows := Simulate(SimConfig{
		Entities: 10, EventsPerEntity: 30, JitterTicks: 2,
		Tick: time.Millisecond, Burst: 4, Seed: 11,
	})
	noSeqPath := filepath.Join(dir, "audit_noseq.csv")
	seqPath := filepath.Join(dir, "audit_seq.csv")
	if err := WriteSimCSV(noSeqPath, rows, false); err != nil {
		t.Fatal(err)
	}
	if err := WriteSimCSV(seqPath, rows, true); err != nil {
		t.Fatal(err)
	}

	loaded, hasSeqCol, err := LoadCSV(noSeqPath)
	if err != nil {
		t.Fatal(err)
	}
	if !hasSeqCol {
		t.Fatal("导出文件始终带 seq 列表头，无序号体现在值为空")
	}
	missing := 0
	for _, r := range loaded {
		if !r.HasSeq {
			missing++
		}
	}
	if missing != len(rows) {
		t.Fatalf("无序号文件应全部缺序号：%d/%d", missing, len(rows))
	}
	amb := CountAmbiguous(loaded)
	if amb <= 0 {
		t.Fatal("同时间戳打平的行应被判为不可定序")
	}
	t.Logf("无序号 CSV：缺字段 %d 条，其中同实体同时间戳、不可定序 %d 条", missing, amb)

	loaded2, _, err := LoadCSV(seqPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range loaded2 {
		if !r.HasSeq || r.Seq < 1 {
			t.Fatal("带序号 CSV 读回应带正序号")
		}
	}
	if CountAmbiguous(loaded2) != 0 {
		t.Fatal("带序号行不参与歧义统计")
	}
}
