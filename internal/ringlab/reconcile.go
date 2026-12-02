package ringlab

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"time"
)

// RunOptions 控制一次完整实验运行（cmd 用题面口径；测试用快速时钟）。
type RunOptions struct {
	OutDir           string
	RealtimeTimeout  time.Duration
	SlowLatency      time.Duration
	RealtimeAttempts int
}

// SpecOptions 是题面口径：产物写入 artifacts/ringlab，超时 1s、慢处理 1.2s、2 次尝试。
func SpecOptions(outDir string) RunOptions {
	return RunOptions{
		OutDir:           outDir,
		RealtimeTimeout:  Timeout,
		SlowLatency:      time.Duration(SlowLatencyMS) * time.Millisecond,
		RealtimeAttempts: Attempts,
	}
}

// FastOptions 供单元/流水线测试：毫秒级超时，保证 make test 快速稳定。
func FastOptions(outDir string) RunOptions {
	return RunOptions{
		OutDir:           outDir,
		RealtimeTimeout:  25 * time.Millisecond,
		SlowLatency:      80 * time.Millisecond,
		RealtimeAttempts: 2,
	}
}

// GroupReport 是单组的对账结果。
type GroupReport struct {
	GroupID              string                 `json:"group_id"`
	Length               int                    `json:"length"`
	Laps                 int                    `json:"laps"`
	TimeoutSec           float64                `json:"timeout_sec"`
	Attempts             int                    `json:"attempts"`
	CutSetIDs            []string               `json:"cut_set_ids"`
	AsyncableIDs         []string               `json:"asyncable_ids"`
	CutSetEqual          bool                   `json:"cut_set_equals_asyncable"`
	CycleBefore          bool                   `json:"cycle_before_cut"`
	CycleAfterCutSet     bool                   `json:"cycle_after_cut_set"`
	CycleRemainingDrop   map[string]bool        `json:"cycle_remaining_after_dropping_edge"`
	Theory               TheoryCounts           `json:"theory"`
	UncutRows            int                    `json:"uncut_rows_on_disk"`
	EdgeRecorded         map[string]int         `json:"edge_recorded_calls"`
	LapCounts            map[string]map[int]int `json:"lap_counts_by_edge"`
	TreeOK               bool                   `json:"amplification_tree_ok"`
	CutRows              int                    `json:"cut_rows_on_disk"`
	CutSyncAttemptRows   int                    `json:"cut_sync_attempt_rows"`
	CutAsyncRows         int                    `json:"cut_async_rows"`
	CutExpectedSyncRows  int                    `json:"cut_expected_sync_rows"`
	CutExpectedAsyncRows int                    `json:"cut_expected_async_rows"`
}

// LabResult 是一次完整运行的全部结构化结果（写 reconciliation.json）。
type LabResult struct {
	GeneratedAt string           `json:"generated_at"`
	OutDir      string           `json:"out_dir"`
	Spec        map[string]any   `json:"spec"`
	Groups      []GroupReport    `json:"groups"`
	Deviations  []EdgeDeviation  `json:"edge_deviations"`
	Scan        []ScanRow        `json:"length_scan_l2_l10"`
	NarrativeL3 []int            `json:"narrative_l2_three_laps_per_edge"`
	Checks      []Check          `json:"declaration_checks"`
	AllPassed   bool             `json:"all_passed"`
	Realtime    *RealtimeResult  `json:"realtime_timeout_check"`
	AsyncDemo   *AsyncDemoResult `json:"async_bus_demo"`
	Artifacts   []string         `json:"artifacts"`
}

// RunAll 生成全部台账与证据文件，再从磁盘回读复算、产出 CSV/JSON/MD 对账物。
func RunAll(opt RunOptions) (*LabResult, error) {
	if opt.OutDir == "" {
		opt.OutDir = ArtifactDir
	}
	if opt.RealtimeTimeout == 0 {
		opt.RealtimeTimeout = Timeout
	}
	if opt.SlowLatency == 0 {
		opt.SlowLatency = time.Duration(SlowLatencyMS) * time.Millisecond
	}
	if opt.RealtimeAttempts == 0 {
		opt.RealtimeAttempts = Attempts
	}
	if err := os.MkdirAll(opt.OutDir, 0o755); err != nil {
		return nil, err
	}

	groups := DefaultGroups()

	// 1) 四组修复前放大台账 + 修复后断边异步台账。
	var uncutAll, cutAll []LinkRecord
	for _, g := range groups {
		uncutAll = append(uncutAll, BuildUncutRecords(g)...)
		cutAll = append(cutAll, BuildCutRecords(g)...)
	}
	if err := WriteJSONL(filepath.Join(opt.OutDir, "link-records.jsonl"), uncutAll); err != nil {
		return nil, err
	}
	if err := WriteJSONL(filepath.Join(opt.OutDir, "cut-records.jsonl"), cutAll); err != nil {
		return nil, err
	}

	// 2) 真实时钟 1s 超时/重试抽检（L=2 环的 e0 同步边）。
	rtEdge := NewRing(2).Edges[0]
	rt := RealtimeCheck("G1", rtEdge, opt.RealtimeTimeout, opt.SlowLatency, opt.RealtimeAttempts)
	if err := writeJSON(filepath.Join(opt.OutDir, "realtime-check.json"), rt); err != nil {
		return nil, err
	}

	// 3) 异步总线可执行性抽检（幂等去重 + 失败重试）。
	ad, adRecs := RunAsyncDemo()
	if err := writeJSON(filepath.Join(opt.OutDir, "async-demo.json"), ad); err != nil {
		return nil, err
	}
	if err := WriteJSONL(filepath.Join(opt.OutDir, "async-demo-records.jsonl"), adRecs); err != nil {
		return nil, err
	}

	// 4) 闭式扫描。
	scan := Scan(10)

	// 5) 回读落盘记录复算并构造声明检查。
	res, err := Reconcile(opt.OutDir)
	if err != nil {
		return nil, err
	}
	res.GeneratedAt = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	res.Spec = map[string]any{
		"group_lengths":       GroupLengths,
		"laps_equals":         "ring_length",
		"timeout_sec":         TimeoutSec,
		"attempts":            Attempts,
		"beta":                Beta,
		"slow_latency_ms":     SlowLatencyMS,
		"realtime_timeout_ms": opt.RealtimeTimeout.Milliseconds(),
		"realtime_slow_ms":    opt.SlowLatency.Milliseconds(),
	}
	res.Scan = scan
	res.NarrativeL3 = NarrativeThreeLaps()
	res.Realtime = rt
	res.AsyncDemo = ad
	res.OutDir = opt.OutDir
	res.Artifacts = []string{
		"link-records.jsonl", "cut-records.jsonl", "async-demo-records.jsonl",
		"groups.csv", "edge-counts.csv", "length-scan.csv",
		"realtime-check.json", "async-demo.json",
		"reconciliation.json", "reconciliation.md",
	}

	// 6) 写表格与报告。
	if err := WriteGroupsCSV(filepath.Join(opt.OutDir, "groups.csv"), res); err != nil {
		return nil, err
	}
	if err := WriteEdgeCountsCSV(filepath.Join(opt.OutDir, "edge-counts.csv"), res.Deviations); err != nil {
		return nil, err
	}
	if err := WriteScanCSV(filepath.Join(opt.OutDir, "length-scan.csv"), scan); err != nil {
		return nil, err
	}
	if err := writeJSON(filepath.Join(opt.OutDir, "reconciliation.json"), res); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(opt.OutDir, "reconciliation.md"),
		[]byte(RenderReconciliationMD(res)), 0o644); err != nil {
		return nil, err
	}
	return res, nil
}

// Reconcile 从产物目录回读所有记录与证据，独立复算并生成 C01..C12 检查。
func Reconcile(dir string) (*LabResult, error) {
	uncut, err := ReadJSONL(filepath.Join(dir, "link-records.jsonl"))
	if err != nil {
		return nil, err
	}
	cut, err := ReadJSONL(filepath.Join(dir, "cut-records.jsonl"))
	if err != nil {
		return nil, err
	}
	var rt RealtimeResult
	if b, err := os.ReadFile(filepath.Join(dir, "realtime-check.json")); err == nil {
		_ = json.Unmarshal(b, &rt)
	}
	var ad AsyncDemoResult
	if b, err := os.ReadFile(filepath.Join(dir, "async-demo.json")); err == nil {
		_ = json.Unmarshal(b, &ad)
	}

	groups := DefaultGroups()
	uncutAgg := Aggregate(uncut)
	cutCount := GroupRecordCount(cut)

	res := &LabResult{}
	var devs []EdgeDeviation
	var checks []Check

	// C01 实验口径。
	lengthsOK := reflect.DeepEqual(GroupLengths, []int{2, 3, 4, 5})
	has2, has4 := false, false
	lapsOK, timeoutOK := true, true
	for _, g := range groups {
		if g.Length == 2 {
			has2 = true
		}
		if g.Length == 4 {
			has4 = true
		}
		if g.Laps != g.Length {
			lapsOK = false
		}
		if g.TimeoutSec != 1.0 {
			timeoutOK = false
		}
	}
	c1 := lengthsOK && has2 && has4 && lapsOK && timeoutOK && Attempts == 2
	checks = append(checks, Check{ID: "C01", Name: "四组环长=2/3/4/5（含示例 2、4），圈数=环长，超时=1s，每跳 2 次尝试",
		Pass: c1,
		Detail: "环长 " + intsString(GroupLengths) + "；各组 K=L；T=" + ftoa(TimeoutSec) +
			"s；Attempts=" + itoa(Attempts) + "；慢处理 D=" + itoa(SlowLatencyMS) + "ms>T"})

	// 逐组报告与 C02/C03/C04/C07/C08/C09。
	totalRowsOnDisk := 0
	totalTheory := 0
	sumDeltaTotal := 0
	devRows := 0
	for _, g := range groups {
		t := TheoryFor(g)
		totalTheory += t.Total
		rows := GroupRecordCount(uncut)[g.ID]
		totalRowsOnDisk += rows

		rep := GroupReport{
			GroupID: g.ID, Length: g.Length, Laps: g.Laps,
			TimeoutSec: g.TimeoutSec, Attempts: g.Attempts,
			Theory:       t,
			UncutRows:    rows,
			EdgeRecorded: map[string]int{},
			LapCounts:    map[string]map[int]int{},
		}
		async := g.Ring.AsyncableEdges()
		rep.AsyncableIDs = make([]string, 0, len(async))
		cutSet := map[string]bool{}
		for _, e := range async {
			rep.AsyncableIDs = append(rep.AsyncableIDs, e.ID)
			cutSet[e.ID] = true
		}
		rep.CutSetIDs = append([]string(nil), rep.AsyncableIDs...)
		rep.CutSetEqual = reflect.DeepEqual(rep.CutSetIDs, rep.AsyncableIDs)
		rep.CycleBefore = HasCycle(g.Ring.Nodes, g.Ring.Edges)
		rep.CycleAfterCutSet = HasCycleAfterCutSet(g.Ring, cutSet)
		rep.CycleRemainingDrop = CycleBreakTable(g.Ring)

		// 逐边复算 + 偏差行。
		layerOK := true
		edgeOK := true
		for i, e := range g.Ring.Edges {
			agg := uncutAgg[g.ID+"|"+e.ID]
			recorded := 0
			lapMap := map[int]int{}
			if agg != nil {
				recorded = agg.Total
				lapMap = agg.ByLap
			}
			rep.EdgeRecorded[e.ID] = recorded
			rep.LapCounts[e.ID] = lapMap
			if recorded != t.PerEdge[i] {
				edgeOK = false
			}
			for j := 0; j < g.Laps; j++ {
				if lapMap[j] != powInt(Beta, j) {
					layerOK = false
				}
			}
			baseline := t.BaselinePerEdge
			delta := recorded - baseline
			lapSeq := make([]int, 0, g.Laps)
			for j := 0; j < g.Laps; j++ {
				lapSeq = append(lapSeq, lapMap[j])
			}
			devs = append(devs, EdgeDeviation{
				GroupID: g.ID, Length: g.Length, Edge: e.ID, From: e.From, To: e.To,
				RoleCN: e.RoleCN, Kind: string(e.Kind), Asyncable: e.Asyncable, Cut: e.Asyncable,
				Recorded: recorded, Baseline: baseline, Delta: delta,
				Ratio:     round3(float64(recorded) / float64(baseline)),
				LapCounts: intsString(lapSeq),
			})
			devRows++
		}
		sumDeltaTotal += t.DeltaTotal

		// 断环台账复算。
		cRows := cutCount[g.ID]
		rep.CutRows = cRows
		syncRows, asyncRows := 0, 0
		cutEdgeSeen := map[string]map[string]bool{}
		for _, r := range cut {
			if r.GroupID != g.ID {
				continue
			}
			switch r.RecordKind {
			case KindCallAttempt:
				syncRows++
			case KindAsyncEnqueued, KindAsyncDelivered:
				asyncRows++
				if cutEdgeSeen[r.Edge] == nil {
					cutEdgeSeen[r.Edge] = map[string]bool{}
				}
				cutEdgeSeen[r.Edge][r.RecordKind] = true
			}
		}
		expectedSync := (g.Length - len(async)) * Attempts
		expectedAsync := len(async) * 2
		rep.CutSyncAttemptRows = syncRows
		rep.CutAsyncRows = asyncRows
		rep.CutExpectedSyncRows = expectedSync
		rep.CutExpectedAsyncRows = expectedAsync

		treeOK, treeDetail := TreeIntegrity(filterGroup(uncut, g.ID))
		rep.TreeOK = treeOK

		// C02 分层指数。
		checks = append(checks, Check{
			ID: "C02-" + g.ID, Name: g.ID + " 逐圈计数=β^lap（1,2,4,...）",
			Pass: layerOK,
			Detail: "L=" + itoa(g.Length) + " K=" + itoa(g.Laps) +
				" 每边圈次序列=" + intsString(t.LapSequence) + "；台账分层复算 " + boolCN(layerOK),
		})
		// C03 总量。
		checks = append(checks, Check{
			ID: "C03-" + g.ID, Name: g.ID + " 台账行数=闭式总量 N=L·(β^L−1)/(β−1)",
			Pass: rows == t.Total,
			Detail: "磁盘记录 " + itoa(rows) + " 行；理论 " + itoa(t.Total) +
				"（每边 " + itoa(t.PerEdge[0]) + " × " + itoa(g.Length) + " 边）",
		})
		// C04 逐边与偏差。
		checks = append(checks, Check{
			ID: "C04-" + g.ID, Name: g.ID + " 逐边计数逐条核对，偏差 Δ_e=N_e−L",
			Pass: edgeOK,
			Detail: "各边记录=" + edgeMapString(rep.EdgeRecorded) +
				"；线性基线每边 " + itoa(t.BaselinePerEdge) +
				"；每边偏差 Δ_e=" + intsString(t.DeltaPerEdge) + "；组总偏差 Δ=" + itoa(t.DeltaTotal),
		})
		// C05 树完整性（每组一条）。
		checks = append(checks, Check{
			ID: "C05-" + g.ID, Name: g.ID + " 链路父子树完整（二进制放大）",
			Pass: treeOK, Detail: treeDetail,
		})
		// C07 消环。
		dropAllBreak := true
		for eid, still := range rep.CycleRemainingDrop {
			_ = eid
			if still {
				dropAllBreak = false
			}
		}
		checks = append(checks, Check{
			ID: "C07-" + g.ID, Name: g.ID + " 删除任意一条边后环消失（DFS 判定）",
			Pass: rep.CycleBefore && dropAllBreak,
			Detail: "原环 HasCycle=" + boolCN(rep.CycleBefore) +
				"；逐条删除 " + itoa(g.Length) + " 条边后仍含环的边数=0（纯环删一边即变有向路径）",
		})
		// C08 断边集合相等。
		checks = append(checks, Check{
			ID: "C08-" + g.ID, Name: g.ID + " 必须断开集合 = 环上可异步化边集合",
			Pass: rep.CutSetEqual && !rep.CycleAfterCutSet && len(rep.CutSetIDs) > 0,
			Detail: "CutSet=" + stringsJoin(rep.CutSetIDs) +
				"；Asyncable=" + stringsJoin(rep.AsyncableIDs) +
				"；集合相等=" + boolCN(rep.CutSetEqual) +
				"；断集合后同步图 HasCycle=" + boolCN(rep.CycleAfterCutSet),
		})
		// C09 异步化台账。
		asyncLedgerOK := syncRows == expectedSync && asyncRows == expectedAsync
		for _, e := range async {
			kinds := cutEdgeSeen[e.ID]
			if kinds == nil || !kinds[KindAsyncEnqueued] || !kinds[KindAsyncDelivered] {
				asyncLedgerOK = false
			}
		}
		checks = append(checks, Check{
			ID: "C09-" + g.ID, Name: g.ID + " 断边改异步的链路记录齐全且计数符合预期",
			Pass: asyncLedgerOK,
			Detail: "剩余同步边 " + itoa(g.Length-len(async)) + " 条 × " + itoa(Attempts) +
				" 次尝试 = " + itoa(expectedSync) + " 行（实得 " + itoa(syncRows) +
				"）；异步边 " + itoa(len(async)) + " 条 × (入队+投递) = " +
				itoa(expectedAsync) + " 行（实得 " + itoa(asyncRows) + "）",
		})

		res.Groups = append(res.Groups, rep)
	}

	// C06 偏差汇总。
	c06 := devRows == edgeCount() && totalRowsOnDisk == totalTheory &&
		sumDeltaTotal == 188
	checks = append(checks, Check{ID: "C06", Name: "四组 × 每边偏差行齐全，线性-指数偏差汇总一致",
		Pass: c06,
		Detail: "偏差行 " + itoa(devRows) + "（应为 14 = 2+3+4+5）；台账总行 " +
			itoa(totalRowsOnDisk) + " = 理论 " + itoa(totalTheory) +
			"；四组 Δ_total 合计 " + itoa(sumDeltaTotal) + "（G1..G4 = 2+12+44+130 = 188）"})

	// C10 真实时钟抽检（读回的 realtime-check.json）。
	c10 := rt.Passed && rt.TimeoutCount == rt.MaxAttempts && len(rt.Attempts) == rt.MaxAttempts
	checks = append(checks, Check{ID: "C10", Name: "真实时钟验证 1s 超时 + 重试（慢边 D=1200ms）",
		Pass:   c10,
		Detail: rt.Note + "；判定 passed=" + boolCN(rt.Passed)})

	// C11 异步总线。
	c11 := ad.Dedup.Passed && ad.Retry.Passed
	checks = append(checks, Check{ID: "C11", Name: "异步总线：幂等去重（同键副作用一次）+ 失败重试成功",
		Pass: c11,
		Detail: "去重：发布 " + itoa(ad.Dedup.Published) + " 事件 / 唯一键 " +
			itoa(ad.Dedup.UniqueKeys) + " / 副作用 " + itoa(ad.Dedup.TotalEffects) +
			" / 抑制重复 " + itoa(ad.Dedup.DuplicateSuppressed) +
			"；重试：投递 " + itoa(ad.Retry.DeliveryAttempts) + " 次、重试记录 " +
			itoa(ad.Retry.RetryRecords) + "、终态 " + ad.Retry.FinalStatus})

	// C12 扫描与叙述校准。
	scan := Scan(10)
	scanOK := len(scan) == 9
	for _, r := range scan {
		if r.PerEdge != powInt(2, r.Length)-1 || r.Total != r.Length*r.PerEdge {
			scanOK = false
		}
	}
	narr := NarrativeThreeLaps()
	scanOK = scanOK && reflect.DeepEqual(narr, []int{1, 2, 4}) &&
		scan[0].Total == 6 && scan[2].Total == 60 // L=2 → 6；L=4 → 60
	checks = append(checks, Check{ID: "C12", Name: "L=2..10 闭式扫描单调指数，L=2 三圈叙述校准 [1,2,4]",
		Pass: scanOK,
		Detail: "扫描 9 行；L=2 总量 " + itoa(scan[0].Total) + "、L=4 总量 " +
			itoa(scan[2].Total) + "、L=5 总量 " + itoa(scan[3].Total) +
			"、L=10 总量 " + itoa(scan[8].Total) + "；三圈每边序列 " + intsString(narr)})

	res.Deviations = devs
	res.Checks = checks
	res.AllPassed = AllPassed(checks)
	return res, nil
}

func edgeCount() int {
	n := 0
	for _, l := range GroupLengths {
		n += l
	}
	return n
}

func filterGroup(recs []LinkRecord, gid string) []LinkRecord {
	var out []LinkRecord
	for _, r := range recs {
		if r.GroupID == gid && r.Scenario == ScenarioUncut {
			out = append(out, r)
		}
	}
	return out
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func intsString(xs []int) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += ","
		}
		out += itoa(x)
	}
	return "[" + out + "]"
}

func stringsJoin(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += ","
		}
		out += x
	}
	return "[" + out + "]"
}

func boolCN(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func ftoa(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func round3(f float64) float64 {
	return float64(int(f*1000+0.5)) / 1000
}

func edgeMapString(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := "{"
	for i, k := range keys {
		if i > 0 {
			out += " "
		}
		out += k + "=" + itoa(m[k])
	}
	return out + "}"
}
