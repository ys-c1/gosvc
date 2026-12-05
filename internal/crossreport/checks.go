package crossreport

import (
	"fmt"
	"math"
)

// runChecks 对 Bundle 做一体化断言；任何一条失败都会让 cmd/crosslab 以非零码退出。
func runChecks(b *Bundle) []Check {
	var checks []Check
	add := func(name string, ok bool, detail string) {
		checks = append(checks, Check{Name: name, OK: ok, Detail: detail})
	}
	ds := BuildDataset()
	reports := ReportCatalog()

	// C1 数据集形状：4 组 × 8 报表 × K 分支 = 112 条慢日志。
	groupCounts := map[int]int{}
	for _, r := range ds.Records {
		groupCounts[r.GroupK]++
	}
	shapeOK := len(ds.Records) == 112 &&
		groupCounts[2] == 16 && groupCounts[3] == 24 &&
		groupCounts[4] == 32 && groupCounts[5] == 40
	add("C01-慢日志112条且分组计数16/24/32/40", shapeOK,
		fmt.Sprintf("records=%d counts=%v", len(ds.Records), groupCounts))

	// C2 聚合集合基数恒等式：|S| == 跨库关联报表数 == 5。
	s := AggregationSet(reports)
	cross := 0
	for _, r := range reports {
		if r.CrossDB() {
			cross++
		}
	}
	add("C02-聚合集合基数=跨库报表数=5",
		b.Catalog.AggSetSize == len(s) && b.Catalog.CrossDBReportCount == cross && len(s) == 5,
		fmt.Sprintf("agg_set=%v cross=%d", AggSetIDs(reports), cross))

	// C3 矩阵形状 64 格。
	modeCount := map[Mode]int{}
	for _, c := range b.MatrixCells {
		modeCount[c.Mode]++
	}
	add("C03-矩阵64格=4组×8报表×2模式", len(b.MatrixCells) == 64 &&
		modeCount[ModeSerial] == 32 && modeCount[ModeParallel] == 32,
		fmt.Sprintf("len=%d modes=%v", len(b.MatrixCells), modeCount))

	// C4 逐格账本恒等式：LogSum/LogMax/Basis 与日志记录重算一致。
	ledgerBad := 0
	for _, c := range b.MatrixCells {
		recs := ds.RecordsForCell(c.GroupK, c.ReportID)
		sum, mx := 0, 0
		for _, r := range recs {
			sum += r.ElapsedMS
			if r.ElapsedMS > mx {
				mx = r.ElapsedMS
			}
		}
		basis := float64(sum)
		if c.Mode == ModeParallel {
			basis = float64(mx)
		}
		if c.LogSumMS != sum || c.LogMaxMS != mx || math.Abs(c.BasisMS-basis) > 1e-9 {
			ledgerBad++
		}
	}
	add("C04-64格账本Σ/max与慢日志逐条一致", ledgerBad == 0, fmt.Sprintf("mismatch=%d", ledgerBad))

	// C5 实测墙钟与账本预测的偏差在容差内（真实 sleep，允许调度抖动）。
	deltaBad := 0
	maxDelta := 0.0
	for _, c := range b.MatrixCells {
		d := math.Abs(c.ReconcileDeltaMS)
		if d > maxDelta {
			maxDelta = d
		}
		if d > 100 { // 100ms 硬容差（机器繁忙时的上界）
			deltaBad++
		}
	}
	add("C05-实测响应与账本预测偏差≤100ms", deltaBad == 0,
		fmt.Sprintf("bad=%d max_abs_delta=%.2fms", deltaBad, maxDelta))

	// C6 同格串行/并行/聚合拼装校验和一致（并行不改语义）。
	checksum := map[string]string{}
	csBad := 0
	for _, c := range b.MatrixCells {
		key := fmt.Sprintf("G%d/%s", c.GroupK, c.ReportID)
		if prev, ok := checksum[key]; ok && prev != c.StitchChecksum {
			csBad++
		}
		checksum[key] = c.StitchChecksum
	}
	for _, c := range b.AggCells {
		key := fmt.Sprintf("G%d/%s", c.GroupK, c.ReportID)
		if prev := checksum[key]; prev != "" && prev != c.StitchChecksum {
			csBad++
		}
	}
	add("C06-串行/并行/聚合拼装结果校验和一致", csBad == 0, fmt.Sprintf("mismatch=%d", csBad))

	// C7 连接峰值：顺序格子串行=1，并行=K。
	peakBad := 0
	for _, c := range b.MatrixCells {
		if c.Mode == ModeSerial && c.PeakConnsTotal != 1 {
			peakBad++
		}
		if c.Mode == ModeParallel && c.PeakConnsTotal != int64(c.BranchCount) {
			peakBad++
		}
	}
	add("C07-矩阵单格峰值连接:串行=1/并行=K", peakBad == 0, fmt.Sprintf("bad=%d", peakBad))

	// C8 超时分类只出现在串行模式，且每条超时都有库数/集合/偏差字段。
	timeoutSerial, timeoutParallel := 0, 0
	fieldBad := 0
	for _, c := range b.MatrixCells {
		if !c.TimedOut {
			continue
		}
		if c.Mode == ModeSerial {
			timeoutSerial++
		} else {
			timeoutParallel++
		}
		if c.GroupK == 0 || c.OverrunMS <= 0 || c.DeadlineMS == 0 {
			fieldBad++
		}
	}
	add("C08-超时格全部为串行且字段齐全", timeoutSerial > 0 && timeoutParallel == 0 && fieldBad == 0,
		fmt.Sprintf("serial_timeouts=%d parallel_timeouts=%d field_bad=%d", timeoutSerial, timeoutParallel, fieldBad))

	// C9 聚合层：5 个 S 报表，应用侧峰值连接=1，层内 DB 峰值=语义库宽。
	aggBad := 0
	for _, c := range b.AggCells {
		if !c.InAggSet || c.AppAggPeak != 1 || c.PeakConnsTotal != int64(c.BranchCount) {
			aggBad++
		}
	}
	add("C09-聚合层应用侧1连接/层内峰值=库宽", len(b.AggCells) == 5 && aggBad == 0,
		fmt.Sprintf("agg_cells=%d bad=%d", len(b.AggCells), aggBad))

	// C10 真实截止实验：每个矩阵超时串行格都被 1500ms 截止，实测落在截止附近。
	demoBad := 0
	for _, c := range b.DeadlineDemo {
		if !c.DeadlineErr || c.MeasuredMS < 1400 || c.MeasuredMS > 1650 {
			demoBad++
		}
	}
	add("C10-截止实验在1500ms真实触发取消", len(b.DeadlineDemo) == timeoutSerial && demoBad == 0,
		fmt.Sprintf("demos=%d bad=%d", len(b.DeadlineDemo), demoBad))

	// C11 GOMAXPROCS 扫描 15 行，相对偏差 ≤5%。
	gpBad := 0
	maxGPRel := 0.0
	for _, r := range b.GomaxprocsSweep {
		if math.Abs(r.RelDeltaPct) > 5 {
			gpBad++
		}
		if math.Abs(r.RelDeltaPct) > maxGPRel {
			maxGPRel = math.Abs(r.RelDeltaPct)
		}
	}
	add("C11-GOMAXPROCS=1/2/16串行偏差≤5%", len(b.GomaxprocsSweep) == 15 && gpBad == 0,
		fmt.Sprintf("rows=%d bad=%d max_abs_rel=%.2f%%", len(b.GomaxprocsSweep), gpBad, maxGPRel))

	// C12 请求并发扫描 24 行，相对偏差 ≤8%。
	ccBad := 0
	maxCCRel := 0.0
	for _, r := range b.ConcurrencySweep {
		if math.Abs(r.RelDeltaPct) > 8 {
			ccBad++
		}
		if math.Abs(r.RelDeltaPct) > maxCCRel {
			maxCCRel = math.Abs(r.RelDeltaPct)
		}
	}
	add("C12-请求并发C=1/4/8串行偏差≤8%", len(b.ConcurrencySweep) == 24 && ccBad == 0,
		fmt.Sprintf("rows=%d bad=%d max_abs_rel=%.2f%%", len(b.ConcurrencySweep), ccBad, maxCCRel))

	// C13 连接压力三场景的峰值与排队/超时。
	var s1, s2, s3 *StressResult
	for _, st := range b.Stress {
		switch st.Config.Name {
		case "serial-c8-cap16":
			s1 = st
		case "parallel-c8-cap16":
			s2 = st
		case "parallel-c8-cap2-dl1600":
			s3 = st
		}
	}
	stressOK := s1 != nil && s2 != nil && s3 != nil &&
		s1.PeakTotalConns == 8 &&
		s2.PeakTotalConns == 40 &&
		s3.PeakTotalConns <= 10 && s3.MaxQueueWaitMS > 100 && s3.TimeoutRequests >= 1
	add("C13-连接放大8→40；小池排队超时复现", stressOK,
		fmt.Sprintf("serial_peak=%d parallel_peak=%d cap2_peak=%d queue_max=%.1fms cap2_timeouts=%d",
			ptrPeak(s1), ptrPeak(s2), ptrPeak(s3), ptrWait(s3), ptrTO(s3)))

	// C14 超时事件账本条数与矩阵超时一致。
	matrixTE := 0
	for _, e := range b.TimeoutEvents {
		if e.Kind == "matrix-classified" {
			matrixTE++
		}
	}
	add("C14-超时事件齐全(矩阵分类+截止+池压)", matrixTE == timeoutSerial && len(b.TimeoutEvents) >= timeoutSerial,
		fmt.Sprintf("timeout_events=%d matrix_classified=%d", len(b.TimeoutEvents), matrixTE))

	return checks
}

func ptrPeak(s *StressResult) int64 {
	if s == nil {
		return -1
	}
	return s.PeakTotalConns
}
func ptrWait(s *StressResult) float64 {
	if s == nil {
		return -1
	}
	return s.MaxQueueWaitMS
}
func ptrTO(s *StressResult) int {
	if s == nil {
		return -1
	}
	return s.TimeoutRequests
}
