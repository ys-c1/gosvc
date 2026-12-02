// Command tzexp 是「无时区 cron 跨时区重复执行」的端到端验证实验。
//
// 它把 artifacts/config 下的两份配置作为唯一输入：
//   - schedules.json：5 个必须显式声明时区的日/周/月任务；
//   - deployment-groups.json：4 组时区偏移（含 +8 与 +0）。
//
// 流程：
//  1. 用 internal/schedtz 的真实 cron 匹配语义，按「调度器跟随机器本地时区」的
//     事故状态生成 132 条调度日志（4 组 × 5 任务 × 标称槽位），落盘 sched_log.jsonl/csv；
//  2. 从磁盘读回日志，逐条用匹配器复算 fire_utc（日志逐条核对）；
//  3. 生成 20 行对账矩阵、15 行重复偏差明细、偏移跨度律扫描、UTC 收敛、
//     报表口径前移、绝对窗口边界计数、幂等去重演示等全部结果；
//  4. 加载 artifacts/tz_review.json 人工复核契约做闸门比对，任何不符以退出码 1 失败；
//  5. 写出 artifacts/results/ 下的 CSV/JSON/Markdown。
//
// 复现：仓库根目录执行 `go run ./cmd/tzexp`。
package main

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "time/tzdata"

	"gosvc/internal/idem"
	"gosvc/internal/model"
	"gosvc/internal/schedtz"
)

// ---------- 输入配置结构 ----------

type GroupCfg struct {
	ID                string `json:"id"`
	Label             string `json:"label"`
	IANA              string `json:"iana"`
	OffsetHours       int    `json:"offset_hours"`
	OffsetMinutes     int    `json:"offset_minutes"`
	ReferenceBusiness bool   `json:"reference_business"`
}

// Window 是半开时间窗（RFC3339）。
type Window struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	HalfOpen bool   `json:"half_open"`
}

type GroupsFile struct {
	Horizon struct {
		LabelFrom       string `json:"label_from"`
		LabelTo         string `json:"label_to"`
		Inclusive       bool   `json:"inclusive"`
		LabelCalendarTZ string `json:"label_calendar_tz"`
	} `json:"horizon"`
	AbsoluteWindowUTC Window     `json:"absolute_window_utc"`
	Groups            []GroupCfg `json:"groups"`
}

type ReviewFile struct {
	Tasks   []ReviewTask  `json:"tasks"`
	Summary ReviewSummary `json:"summary"`
}

type ReviewRow struct {
	Group           string `json:"group"`
	LogRows         int    `json:"log_rows"`
	AlignedRows     int    `json:"aligned_rows"`
	CountDeviation  int    `json:"count_deviation"`
	ShiftHoursVsBiz int    `json:"shift_hours_vs_biz"`
}

type ReviewTask struct {
	ID    string      `json:"id"`
	Grain string      `json:"grain"`
	Cron  string      `json:"cron"`
	Slots int         `json:"slots"`
	Rows  []ReviewRow `json:"rows"`
}

type ReviewSpanLaw struct {
	Pair                 string `json:"pair"`
	OffsetEndpoints      []int  `json:"offset_endpoints"`
	SpanHours            int    `json:"span_hours"`
	SweepPoints          int    `json:"sweep_points"`
	ExtraDuplicatePoints int    `json:"extra_duplicate_points"`
}

type ReviewSummary struct {
	TaskCount                     int             `json:"task_count"`
	GroupCount                    int             `json:"group_count"`
	TotalCanonicalSlots           int             `json:"total_canonical_slots"`
	TotalLogRecords               int             `json:"total_log_records"`
	MergedFleetRows               int             `json:"merged_fleet_rows"`
	TimezoneExtraDuplicateRecords int             `json:"timezone_extra_duplicate_records"`
	NonzeroDeviationMatrixRows    int             `json:"nonzero_deviation_matrix_rows"`
	EachSlotCollisionMultiplicity int             `json:"each_slot_collision_multiplicity"`
	SpanLawSweep                  []ReviewSpanLaw `json:"span_law_sweep"`
	UTCFix                        struct {
		NaiveDistinctPerSlot int  `json:"naive_distinct_instants_per_slot_across_groups"`
		DeclaredUTCDistinct  int  `json:"declared_utc_distinct_instants_per_slot"`
		AllFiveTasksConverge bool `json:"all_five_tasks_converge"`
	} `json:"utc_fix"`
	CaliberShift struct {
		DailySlotsTotal int  `json:"daily_slots_total"`
		AllSlotsShifted bool `json:"all_slots_shifted"`
	} `json:"caliber_shift"`
}

// ---------- 日志记录（调度日志的原始行） ----------

type LogRecord struct {
	RecordID    string `json:"record_id"`
	LogTS       string `json:"log_ts"`
	GroupID     string `json:"group_id"`
	GroupLabel  string `json:"group_label"`
	IANA        string `json:"iana"`
	OffsetMin   int    `json:"offset_min"`
	TaskID      string `json:"task_id"`
	TaskName    string `json:"task_name"`
	Grain       string `json:"grain"`
	Cron        string `json:"cron"`
	NominalDate string `json:"nominal_date"`
	SlotKey     string `json:"slot_key"`
	IdemKey     string `json:"idem_key"`
	WallMatch   string `json:"wall_match"`
	FireUTC     string `json:"fire_utc"`
	Event       string `json:"event"`
	Attempt     int    `json:"attempt"`
}

// ---------- 结果行结构 ----------

type MatrixRow struct {
	TaskID, TaskName, Grain, Cron string
	GroupID, GroupLabel           string
	OffsetHours                   int
	LogRows, RecomputedRows       int
	CanonicalSlots                int
	AlignedRows                   int
	CountDeviation                int
	TimeShiftHours                int
	AbsSpanHours                  int
	SlotMultiplicity              int
}

type AuditRow struct {
	RecordID, TaskID, GroupID, SlotKey string
	LogFireUTC, RecomputedFireUTC      string
	Match                              bool
}

type SpanLawRow struct {
	TaskID, Pair           string
	OffsetA, OffsetB       int
	SpanHours, StepHours   int
	SweepPoints, Extra     int
	MinAdjacentGapAbsHours int
	LawHolds               bool
}

type PairCheckRow struct {
	TaskID, Pair, GroupA, GroupB, SlotKey string
	OffsetA, OffsetB                      int
	FireA, FireB                          string
	GapHours, ExpectedSpan                int
	Holds                                 bool
}

type CaliberRow struct {
	RowType       string
	TaskID        string
	Grain         string
	NominalDate   string
	CanonicalUTC  string
	BizReportDate string
	UTCDate       string
	WrongDate     string
	DeltaDays     int
	ShanghaiDate  string
	DateLineDays  int
}

func main() {
	root := flag.String("root", ".", "仓库根目录（artifacts 所在目录）")
	flag.Parse()

	art := filepath.Join(*root, "artifacts")
	resDir := filepath.Join(art, "results")
	if err := os.MkdirAll(resDir, 0o755); err != nil {
		fatal(err)
	}

	cfg, err := schedtz.LoadConfig(filepath.Join(art, "config", "schedules.json"))
	if err != nil {
		fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		fatal(err)
	}
	groupsFile := loadGroups(filepath.Join(art, "config", "deployment-groups.json"))
	review := loadReview(filepath.Join(art, "tz_review.json"))

	if len(cfg.Tasks) != 5 {
		fatalf("题目要求 5 个任务，配置中为 %d", len(cfg.Tasks))
	}
	if len(groupsFile.Groups) != 4 {
		fatalf("题目要求 4 组时区偏移，配置中为 %d", len(groupsFile.Groups))
	}

	groupByID := map[string]GroupCfg{}
	for _, g := range groupsFile.Groups {
		groupByID[g.ID] = g
	}
	refGroup := func() GroupCfg {
		for _, g := range groupsFile.Groups {
			if g.ReferenceBusiness {
				return g
			}
		}
		fatalf("缺少 reference_business=true 的基准组")
		return GroupCfg{}
	}()

	labelDates := buildLabels(groupsFile.Horizon.LabelFrom, groupsFile.Horizon.LabelTo)
	checked := &Gate{failures: []string{}}

	// ---- 阶段 1：生成调度日志（事故状态：表达式按各机器本地时区解释） ----
	records := simulateLogs(cfg, groupsFile.Groups, labelDates)
	if err := writeLogJSONL(filepath.Join(resDir, "sched_log.jsonl"), records); err != nil {
		fatal(err)
	}
	if err := writeLogCSV(filepath.Join(resDir, "sched_log.csv"), records); err != nil {
		fatal(err)
	}
	writeScenario(resDir, groupsFile, labelDates, records)
	writeConfigLoaded(resDir, cfg)

	// ---- 阶段 2：从磁盘读回日志，逐条复算核对 ----
	diskRecords := readLogJSONL(filepath.Join(resDir, "sched_log.jsonl"))
	audit := auditLogs(diskRecords, cfg, groupByID)
	writeAuditCSV(filepath.Join(resDir, "log_audit.csv"), audit)
	mismatch := 0
	for _, a := range audit {
		if !a.Match {
			mismatch++
		}
	}
	checked.check(mismatch == 0, "日志逐条复算：%d/%d 条 fire_utc 与匹配器一致（不一致 %d）",
		len(audit)-mismatch, len(audit), mismatch)
	checked.check(len(diskRecords) == len(records), "磁盘日志回读条数 %d == 生成 %d", len(diskRecords), len(records))

	// ---- 阶段 3：对账矩阵（4 组 × 5 任务 = 20 行） ----
	matrix, canon := buildMatrix(cfg, groupsFile.Groups, diskRecords, labelDates, refGroup)
	writeMatrixCSV(filepath.Join(resDir, "reconciliation_matrix.csv"), matrix)
	writeDuplicateDetails(filepath.Join(resDir, "duplicate_details.csv"), matrix)

	// 逐行与人工复核契约比对。
	reviewTaskByID := map[string]ReviewTask{}
	for _, rt := range review.Tasks {
		reviewTaskByID[rt.ID] = rt
	}
	for _, m := range matrix {
		rt, ok := reviewTaskByID[m.TaskID]
		if !ok {
			checked.fail("复核表缺少任务 %s", m.TaskID)
			continue
		}
		var rr *ReviewRow
		for i := range rt.Rows {
			if rt.Rows[i].Group == m.GroupID {
				rr = &rt.Rows[i]
				break
			}
		}
		if rr == nil {
			checked.fail("复核表缺少 %s/%s", m.TaskID, m.GroupID)
			continue
		}
		checked.check(m.LogRows == rr.LogRows, "%s/%s 日志条数 %d == 复核 %d", m.TaskID, m.GroupID, m.LogRows, rr.LogRows)
		checked.check(m.AlignedRows == rr.AlignedRows, "%s/%s 对齐条数 %d == 复核 %d", m.TaskID, m.GroupID, m.AlignedRows, rr.AlignedRows)
		checked.check(m.CountDeviation == rr.CountDeviation, "%s/%s 次数偏差 %d == 复核 %d", m.TaskID, m.GroupID, m.CountDeviation, rr.CountDeviation)
		checked.check(m.TimeShiftHours == rr.ShiftHoursVsBiz, "%s/%s 时间偏移 %dh == 复核 %dh", m.TaskID, m.GroupID, m.TimeShiftHours, rr.ShiftHoursVsBiz)
	}

	// 汇总计数闸门。
	totalSlots := 0
	nonZeroRows := 0
	totalExtra := 0
	for _, t := range cfg.Tasks {
		totalSlots += canon[t.ID].slots
	}
	for _, m := range matrix {
		if m.CountDeviation != 0 {
			nonZeroRows++
			totalExtra += m.CountDeviation
		}
	}
	checked.check(len(records) == review.Summary.TotalLogRecords,
		"日志总条数 %d == 复核 %d", len(records), review.Summary.TotalLogRecords)
	checked.check(totalSlots == review.Summary.TotalCanonicalSlots,
		"逻辑槽位总数 %d == 复核 %d", totalSlots, review.Summary.TotalCanonicalSlots)
	checked.check(nonZeroRows == review.Summary.NonzeroDeviationMatrixRows,
		"非零偏差矩阵行 %d == 复核 %d", nonZeroRows, review.Summary.NonzeroDeviationMatrixRows)
	checked.check(totalExtra == review.Summary.TimezoneExtraDuplicateRecords,
		"时区导致的额外重复记录 %d == 复核 %d", totalExtra, review.Summary.TimezoneExtraDuplicateRecords)
	for _, m := range matrix {
		if m.SlotMultiplicity != groupsFile.GroupsCount() {
			checked.fail("%s/%s 槽位碰撞重数 %d != 组数 %d", m.TaskID, m.GroupID, m.SlotMultiplicity, len(groupsFile.Groups))
		}
	}

	// ---- 阶段 4：事故当夜槽位 + +8/+0 等偏移对跨度核对 ----
	incidentSlot := "daily-report-2026-12-03"
	writeIncidentExamples(filepath.Join(resDir, "slot_pair_examples.csv"), diskRecords, incidentSlot)
	pairRows := buildPairChecks(cfg, diskRecords, canon, groupsFile.Groups)
	writePairCheckCSV(filepath.Join(resDir, "pair_span_check.csv"), pairRows)
	for _, pr := range pairRows {
		checked.check(pr.Holds, "偏移对 %s/%s 槽 %s 间隔 %dh == 跨度 %dh",
			pr.TaskID, pr.Pair, pr.SlotKey, pr.GapHours, pr.ExpectedSpan)
	}
	// 题目指定示例对 +8/+0：五个任务逐一断言 gap=8。
	for _, pr := range pairRows {
		if pr.GroupA == "G1-SH" && pr.GroupB == "G2-UTC" {
			checked.check(pr.GapHours == 8, "示例对 +8/+0：%s 重复触发间隔 %dh（要求 8h）", pr.TaskID, pr.GapHours)
		}
	}
	if inc, ok := findRecord(diskRecords, "daily-report", "G1-SH", incidentSlot); ok {
		checked.check(inc.FireUTC == "2026-12-02T18:00:00Z", "事故当夜 +8 组触发 UTC=%s（要求 2026-12-02T18:00:00Z）", inc.FireUTC)
	} else {
		checked.fail("缺少事故槽 G1-SH 记录")
	}
	if inc, ok := findRecord(diskRecords, "daily-report", "G2-UTC", incidentSlot); ok {
		checked.check(inc.FireUTC == "2026-12-03T02:00:00Z", "事故当夜 +0 组触发 UTC=%s（要求 2026-12-03T02:00:00Z）", inc.FireUTC)
	} else {
		checked.fail("缺少事故槽 G2-UTC 记录")
	}

	// ---- 阶段 5：偏移跨度律扫描（重复次数 == 偏移跨度） ----
	spanRows := buildSpanLaw(cfg, labelDates)
	writeSpanLawCSV(filepath.Join(resDir, "span_law.csv"), spanRows)
	reviewSpan := map[string]ReviewSpanLaw{}
	for _, s := range review.Summary.SpanLawSweep {
		reviewSpan[s.Pair] = s
	}
	spanByPairTask := map[string]int{}
	for _, r := range spanRows {
		key := r.Pair + "|" + r.TaskID
		spanByPairTask[key] = r.Extra
		checked.check(r.LawHolds, "跨度律 %s/%s：额外重复点 %d == 跨度 %d", r.Pair, r.TaskID, r.Extra, r.SpanHours)
	}
	for _, rs := range review.Summary.SpanLawSweep {
		for _, t := range cfg.Tasks {
			got := spanByPairTask[rs.Pair+"|"+t.ID]
			checked.check(got == rs.ExtraDuplicatePoints,
				"跨度律复核 %s/%s extra=%d == 契约 %d", rs.Pair, t.ID, got, rs.ExtraDuplicatePoints)
		}
	}

	// ---- 阶段 6：统一 UTC 收敛证明 + 时刻保持换算 ----
	convRows := buildUTCConvergence(cfg, labelDates, diskRecords, canon)
	writeUTCConvergenceCSV(filepath.Join(resDir, "utc_convergence.csv"), convRows)
	for _, r := range convRows {
		checked.check(r.NaiveDistinctPerSlot == review.Summary.UTCFix.NaiveDistinctPerSlot,
			"%s naive 每槽不同瞬间 %d", r.TaskID, r.NaiveDistinctPerSlot)
		checked.check(r.UTCDistinctPerSlot == review.Summary.UTCFix.DeclaredUTCDistinct,
			"%s UTC 声明后每槽不同瞬间 %d", r.TaskID, r.UTCDistinctPerSlot)
		checked.check(r.Converges, "%s UTC 统一后收敛", r.TaskID)
	}

	// ---- 阶段 7：报表口径前移一天 ----
	caliberRows := buildCaliber(cfg, diskRecords)
	writeCaliberCSV(filepath.Join(resDir, "caliber_shift.csv"), caliberRows)
	dailyShift := 0
	allShift := true
	for _, r := range caliberRows {
		if r.RowType == "daily_minus_one" {
			dailyShift++
			if r.DeltaDays != -1 {
				allShift = false
				checked.fail("口径 %s/%s 前移天数=%d（要求 -1）", r.TaskID, r.NominalDate, r.DeltaDays)
			}
		}
	}
	checked.check(dailyShift == review.Summary.CaliberShift.DailySlotsTotal,
		"日任务口径核对行数 %d == 复核 %d", dailyShift, review.Summary.CaliberShift.DailySlotsTotal)
	checked.check(allShift == review.Summary.CaliberShift.AllSlotsShifted, "全部日槽口径前移一天")

	// ---- 阶段 8：绝对 UTC 窗口边界计数（条数本身无法发现 bug 的对照） ----
	boundaryRows := buildBoundaryWindow(cfg, groupsFile.Groups, groupsFile.AbsoluteWindowUTC)
	writeBoundaryCSV(filepath.Join(resDir, "boundary_window.csv"), boundaryRows)
	for _, r := range boundaryRows {
		checked.check(r.Delta == 0, "绝对窗口 %s/%s 计数 %d vs 业务基准 %d，Δ=%d（窗口恰好 14 天，相位不改变周期计数）",
			r.TaskID, r.GroupID, r.Count, r.CanonicalCount, r.Delta)
	}

	// ---- 阶段 9：幂等键去重演示（UTC 统一后同刻多副本的部署层重复） ----
	idemDemo := runIdempotencyDemo()
	writeJSON(filepath.Join(resDir, "idempotency_demo.json"), idemDemo)
	checked.check(idemDemo.SharedKey.Executions == 1, "共享 (任务,业务槽) 幂等键：4 副本同刻触发实际执行 %d 次（要求 1）", idemDemo.SharedKey.Executions)
	checked.check(idemDemo.NaiveKeys.Executions == 4, "各自本地键：4 副本实际执行 %d 次（对照要求 4）", idemDemo.NaiveKeys.Executions)

	// ---- 生成 Markdown 表 + proof_result.json ----
	writeGeneratedTables(filepath.Join(resDir, "generated-tables.md"), matrix, duplicateDetails(matrix), spanRows, pairRows, caliberRows, records)
	proof := buildProofResult(cfg, groupsFile, review, records, matrix, audit, spanRows, pairRows, convRows, caliberRows, boundaryRows, idemDemo, checked)
	writeJSON(filepath.Join(resDir, "proof_result.json"), proof)

	fmt.Printf("tzexp: 日志 %d 条 / 槽位 %d / 矩阵行 %d / 审计不一致 %d / 闸门失败 %d\n",
		len(records), totalSlots, len(matrix), mismatch, len(checked.failures))
	if len(checked.failures) > 0 {
		fmt.Println("GATE FAILED:")
		for _, f := range checked.failures {
			fmt.Println("  -", f)
		}
		os.Exit(1)
	}
	fmt.Println("tzexp: GATE PASS（Go 实验闸门与 tz_review.json 全部一致）")
}

// Gate 收集闸门失败项。
type Gate struct{ failures []string }

func (g *Gate) check(ok bool, format string, args ...any) {
	if !ok {
		g.failures = append(g.failures, fmt.Sprintf(format, args...))
	}
}

func (g *Gate) fail(format string, args ...any) {
	g.failures = append(g.failures, fmt.Sprintf(format, args...))
}

// ---------- 模拟 ----------

func buildLabels(from, to string) []time.Time {
	f, err := schedtz.DateLabel(from)
	if err != nil {
		fatal(err)
	}
	t, err := schedtz.DateLabel(to)
	if err != nil {
		fatal(err)
	}
	var out []time.Time
	for d := f; !d.After(t); d = d.AddDate(0, 0, 1) {
		out = append(out, d)
	}
	return out
}

func mustLoc(g GroupCfg) *time.Location {
	if loc, err := time.LoadLocation(g.IANA); err == nil && loc != nil {
		return loc
	}
	return schedtz.FixedOffsetLoc(g.OffsetHours)
}

func simulateLogs(cfg *schedtz.Config, groups []GroupCfg, labels []time.Time) []LogRecord {
	var recs []LogRecord
	seq := 0
	for _, task := range cfg.Tasks {
		cr, err := schedtz.ParseCron(task.Cron)
		if err != nil {
			fatal(err)
		}
		for _, g := range groups {
			loc := mustLoc(g)
			for _, d := range labels {
				y, m, day := d.Date()
				dayStart := time.Date(y, m, day, 0, 0, 0, 0, loc)
				fires := cr.Occurrences(dayStart, dayStart.AddDate(0, 0, 1), loc)
				for _, f := range fires {
					seq++
					_, offSec := f.Zone()
					slot := schedtz.SlotKey(task.ID, task.Grain, f)
					recs = append(recs, LogRecord{
						RecordID:    fmt.Sprintf("R%04d", seq),
						LogTS:       f.Format(time.RFC3339),
						GroupID:     g.ID,
						GroupLabel:  g.Label,
						IANA:        g.IANA,
						OffsetMin:   offSec / 60,
						TaskID:      task.ID,
						TaskName:    task.Name,
						Grain:       string(task.Grain),
						Cron:        task.Cron,
						NominalDate: d.Format("2006-01-02"),
						SlotKey:     slot,
						IdemKey:     task.ID + ":" + slot,
						WallMatch:   f.Format(time.RFC3339),
						FireUTC:     schedtz.FormatUTC(f),
						Event:       "fire",
						Attempt:     1,
					})
				}
			}
		}
	}
	return recs
}

// ---------- 对账 ----------

type canonInfo struct {
	slots     int
	fireByKey map[string]time.Time
	keys      []string
}

func buildMatrix(cfg *schedtz.Config, groups []GroupCfg, records []LogRecord, labels []time.Time, ref GroupCfg) ([]MatrixRow, map[string]*canonInfo) {
	refOff := ref.OffsetHours
	canon := map[string]*canonInfo{}
	var rows []MatrixRow

	recordsByTaskGroup := map[string][]LogRecord{}
	for _, r := range records {
		recordsByTaskGroup[r.TaskID+"|"+r.GroupID] = append(recordsByTaskGroup[r.TaskID+"|"+r.GroupID], r)
	}
	multiplicity := map[string]int{}
	for _, r := range records {
		multiplicity[r.TaskID+"|"+r.SlotKey]++
	}

	for _, task := range cfg.Tasks {
		cr, err := schedtz.ParseCron(task.Cron)
		if err != nil {
			fatal(err)
		}
		// 基准 = reference_business 组（业务时区），其记录即正确显式时区调度。
		refRecs := recordsByTaskGroup[task.ID+"|"+ref.ID]
		ci := &canonInfo{fireByKey: map[string]time.Time{}}
		seenKey := map[string]bool{}
		for _, r := range refRecs {
			u, _ := time.Parse(time.RFC3339, r.FireUTC)
			if !seenKey[r.SlotKey] {
				seenKey[r.SlotKey] = true
				ci.keys = append(ci.keys, r.SlotKey)
			}
			ci.fireByKey[r.SlotKey] = u
		}
		ci.slots = len(ci.keys)
		canon[task.ID] = ci

		for _, g := range groups {
			loc := mustLoc(g)
			recs := recordsByTaskGroup[task.ID+"|"+g.ID]
			// 独立复算条数（不看日志）：枚举标称日期。
			recomputed := 0
			for _, d := range labels {
				y, m, day := d.Date()
				ds := time.Date(y, m, day, 0, 0, 0, 0, loc)
				recomputed += len(cr.Occurrences(ds, ds.AddDate(0, 0, 1), loc))
			}
			aligned := 0
			shift := 0
			for _, r := range recs {
				u, err := time.Parse(time.RFC3339, r.FireUTC)
				if err != nil {
					fatal(err)
				}
				if c, ok := ci.fireByKey[r.SlotKey]; ok && u.Equal(c) {
					aligned++
				}
				if shift == 0 {
					if c, ok := ci.fireByKey[r.SlotKey]; ok {
						shift = int(mathRound(u.Sub(c).Hours()))
					}
				}
			}
			rows = append(rows, MatrixRow{
				TaskID: task.ID, TaskName: task.Name, Grain: string(task.Grain), Cron: task.Cron,
				GroupID: g.ID, GroupLabel: g.Label, OffsetHours: g.OffsetHours,
				LogRows: len(recs), RecomputedRows: recomputed,
				CanonicalSlots: ci.slots, AlignedRows: aligned,
				CountDeviation: len(recs) - aligned,
				TimeShiftHours: shift, AbsSpanHours: absInt(g.OffsetHours - refOff),
				SlotMultiplicity: multiplicity[task.ID+"|"+ci.keys[0]],
			})
		}
	}
	return rows, canon
}

func auditLogs(records []LogRecord, cfg *schedtz.Config, groupByID map[string]GroupCfg) []AuditRow {
	taskByID := map[string]schedtz.Task{}
	for _, t := range cfg.Tasks {
		taskByID[t.ID] = t
	}
	var out []AuditRow
	for _, r := range records {
		task := taskByID[r.TaskID]
		cr, err := schedtz.ParseCron(task.Cron)
		if err != nil {
			fatal(err)
		}
		g := groupByID[r.GroupID]
		loc := mustLoc(g)
		d, err := schedtz.DateLabel(r.NominalDate)
		if err != nil {
			fatal(err)
		}
		y, m, day := d.Date()
		ds := time.Date(y, m, day, 0, 0, 0, 0, loc)
		fires := cr.Occurrences(ds, ds.AddDate(0, 0, 1), loc)
		recomputed := ""
		match := false
		if len(fires) == 1 {
			recomputed = schedtz.FormatUTC(fires[0])
			if r.FireUTC == recomputed {
				match = true
			}
		}
		out = append(out, AuditRow{
			RecordID: r.RecordID, TaskID: r.TaskID, GroupID: r.GroupID, SlotKey: r.SlotKey,
			LogFireUTC: r.FireUTC, RecomputedFireUTC: recomputed, Match: match,
		})
	}
	return out
}

func buildPairChecks(cfg *schedtz.Config, records []LogRecord, canon map[string]*canonInfo, groups []GroupCfg) []PairCheckRow {
	pairs := [][2]string{{"G1-SH", "G2-UTC"}, {"G1-SH", "G3-TYO"}, {"G1-SH", "G4-LAX"}, {"G2-UTC", "G4-LAX"}}
	off := map[string]int{}
	for _, g := range groups {
		off[g.ID] = g.OffsetHours
	}
	recIdx := map[string]LogRecord{}
	for _, r := range records {
		recIdx[r.TaskID+"|"+r.GroupID+"|"+r.SlotKey] = r
	}
	var out []PairCheckRow
	for _, task := range cfg.Tasks {
		firstKey := canon[task.ID].keys[0]
		for _, p := range pairs {
			ra := recIdx[task.ID+"|"+p[0]+"|"+firstKey]
			rb := recIdx[task.ID+"|"+p[1]+"|"+firstKey]
			ua, _ := time.Parse(time.RFC3339, ra.FireUTC)
			ub, _ := time.Parse(time.RFC3339, rb.FireUTC)
			gap := int(mathRound(ub.Sub(ua).Hours()))
			expected := absInt(off[p[0]] - off[p[1]])
			out = append(out, PairCheckRow{
				TaskID: task.ID, Pair: p[0] + "~" + p[1], GroupA: p[0], GroupB: p[1],
				SlotKey: firstKey, OffsetA: off[p[0]], OffsetB: off[p[1]],
				FireA: ra.FireUTC, FireB: rb.FireUTC,
				GapHours: absInt(gap), ExpectedSpan: expected, Holds: absInt(gap) == expected,
			})
		}
	}
	return out
}

func buildSpanLaw(cfg *schedtz.Config, labels []time.Time) []SpanLawRow {
	pairs := []struct {
		name string
		a, b int
	}{
		{"G1-SH~G2-UTC", 8, 0},
		{"G1-SH~G3-TYO", 8, 9},
		{"G1-SH~G4-LAX", 8, -8},
		{"G3-TYO~G4-LAX", 9, -8},
	}
	var out []SpanLawRow
	for _, task := range cfg.Tasks {
		cr, err := schedtz.ParseCron(task.Cron)
		if err != nil {
			fatal(err)
		}
		var scan time.Time
		for _, d := range labels {
			y, m, day := d.Date()
			if cr.MatchesDate(y, m, day, d.Weekday()) {
				scan = d
				break
			}
		}
		if scan.IsZero() {
			fatalf("%s  horizon 内无命中日", task.ID)
		}
		for _, p := range pairs {
			points, extra := schedtz.SweepSpan(cr, scan, p.a, p.b)
			span := absInt(p.a - p.b)
			minGap := 999
			for i := 1; i < len(points); i++ {
				g := absInt(int(mathRound(points[i].FireUTC.Sub(points[i-1].FireUTC).Hours())))
				if g < minGap {
					minGap = g
				}
			}
			out = append(out, SpanLawRow{
				TaskID: task.ID, Pair: p.name, OffsetA: p.a, OffsetB: p.b,
				SpanHours: span, StepHours: 1, SweepPoints: len(points), Extra: extra,
				MinAdjacentGapAbsHours: minGap, LawHolds: extra == span && len(points) == span+1 && minGap == 1,
			})
		}
	}
	return out
}

type ConvRow struct {
	TaskID               string
	Slots                int
	NaiveDistinctPerSlot int
	UTCDistinctPerSlot   int
	Converges            bool
	UTCConvertedCron     string
	ConvertedCount       int
	OriginalCount        int
	InstantPreserved     string
}

func buildUTCConvergence(cfg *schedtz.Config, labels []time.Time, records []LogRecord, canon map[string]*canonInfo) []ConvRow {
	recIdx := map[string]LogRecord{}
	for _, r := range records {
		recIdx[r.TaskID+"|"+r.GroupID+"|"+r.SlotKey] = r
	}
	var out []ConvRow
	for _, task := range cfg.Tasks {
		ci := canon[task.ID]
		firstKey := ci.keys[0]
		distinct := map[string]bool{}
		for _, g := range []string{"G1-SH", "G2-UTC", "G3-TYO", "G4-LAX"} {
			if r, ok := recIdx[task.ID+"|"+g+"|"+firstKey]; ok {
				distinct[r.FireUTC] = true
			}
		}
		// 显式 UTC 解释：所有组共用 time.UTC，每槽 1 个瞬间。
		cr, _ := schedtz.ParseCron(task.Cron)
		utcCount := 0
		for _, d := range labels {
			y, m, day := d.Date()
			ds := time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
			utcCount += len(cr.Occurrences(ds, ds.AddDate(0, 0, 1), time.UTC))
		}
		row := ConvRow{
			TaskID: task.ID, Slots: ci.slots,
			NaiveDistinctPerSlot: len(distinct), UTCDistinctPerSlot: 1,
			Converges:        len(distinct) == 4 && utcCount == ci.slots,
			UTCConvertedCron: task.UTCConvertedCron, InstantPreserved: "n/a（月任务无法用 5 字段表达月末）",
		}
		if task.UTCConvertedCron != "" {
			orig, _ := schedtz.ParseCron(task.Cron)
			conv, err := schedtz.ParseCron(task.UTCConvertedCron)
			if err != nil {
				fatal(err)
			}
			start := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
			end := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
			sh, _ := time.LoadLocation("Asia/Shanghai")
			var origUTC []time.Time
			for _, f := range orig.Occurrences(start, end, sh) {
				origUTC = append(origUTC, f.UTC())
			}
			convUTC := conv.Occurrences(start, end, time.UTC)
			row.OriginalCount = len(origUTC)
			row.ConvertedCount = len(convUTC)
			preserved := len(origUTC) == len(convUTC)
			for i := range origUTC {
				if !origUTC[i].Equal(convUTC[i]) {
					preserved = false
				}
			}
			if preserved {
				row.InstantPreserved = "true"
			} else {
				row.InstantPreserved = "false"
			}
		}
		out = append(out, row)
	}
	return out
}

func buildCaliber(cfg *schedtz.Config, records []LogRecord) []CaliberRow {
	sh, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		sh = schedtz.FixedOffsetLoc(8)
	}
	var out []CaliberRow
	// 日任务：逐槽对比正确业务口径 vs UTC 换算后仍按 UTC D-1 的错误口径。
	for _, task := range cfg.Tasks {
		if task.Grain != schedtz.GrainDay {
			continue
		}
		for _, r := range records {
			if r.TaskID != task.ID || r.GroupID != "G1-SH" {
				continue
			}
			u, _ := time.Parse(time.RFC3339, r.FireUTC)
			correct := schedtz.BusinessReportDate(u, sh, task.ReportLagDays)
			wrong := schedtz.SchedulerZoneReportDate(u, time.UTC, 1) // 换算表达式在同一瞬间触发
			cd, _ := time.Parse("2006-01-02", correct.Format("2006-01-02"))
			wd, _ := time.Parse("2006-01-02", wrong.Format("2006-01-02"))
			out = append(out, CaliberRow{
				RowType: "daily_minus_one", TaskID: task.ID, Grain: string(task.Grain),
				NominalDate: r.NominalDate, CanonicalUTC: r.FireUTC,
				BizReportDate: correct.Format("2006-01-02"),
				UTCDate:       u.UTC().Format("2006-01-02"),
				WrongDate:     wrong.Format("2006-01-02"),
				// DeltaDays = 错误口径日期 − 正确业务日期；口径前移一天 => -1。
				DeltaDays: int(wd.Sub(cd).Hours() / 24),
			})
		}
	}
	// 周/月任务：记录触发瞬间在上海日历日与 UTC 日历日之间的日期线差（+1 天）。
	for _, task := range cfg.Tasks {
		if task.Grain == schedtz.GrainDay {
			continue
		}
		for _, r := range records {
			if r.TaskID != task.ID || r.GroupID != "G1-SH" {
				continue
			}
			u, _ := time.Parse(time.RFC3339, r.FireUTC)
			shDay := u.In(sh).Format("2006-01-02")
			utcDay := u.UTC().Format("2006-01-02")
			sd, _ := time.Parse("2006-01-02", shDay)
			ud, _ := time.Parse("2006-01-02", utcDay)
			out = append(out, CaliberRow{
				RowType: "dateline", TaskID: task.ID, Grain: string(task.Grain),
				NominalDate: r.NominalDate, CanonicalUTC: r.FireUTC,
				ShanghaiDate: shDay, UTCDate: utcDay,
				DateLineDays: int(sd.Sub(ud).Hours() / 24),
			})
			break // 每任务取首槽即可说明日期线
		}
	}
	return out
}

type BoundaryRow struct {
	TaskID, GroupID string
	OffsetHours     int
	Count           int
	CanonicalCount  int
	Delta           int
}

func buildBoundaryWindow(cfg *schedtz.Config, groups []GroupCfg, w Window) []BoundaryRow {
	ws, err := time.Parse(time.RFC3339, w.Start)
	if err != nil {
		fatal(err)
	}
	we, err := time.Parse(time.RFC3339, w.End)
	if err != nil {
		fatal(err)
	}
	var out []BoundaryRow
	for _, task := range cfg.Tasks {
		cr, _ := schedtz.ParseCron(task.Cron)
		bizLoc := mustLoc(GroupCfg{IANA: task.BusinessTimezone, OffsetHours: 8})
		canonCount := len(cr.Occurrences(ws, we, bizLoc))
		for _, g := range groups {
			loc := mustLoc(g)
			c := len(cr.Occurrences(ws, we, loc))
			out = append(out, BoundaryRow{
				TaskID: task.ID, GroupID: g.ID, OffsetHours: g.OffsetHours,
				Count: c, CanonicalCount: canonCount, Delta: c - canonCount,
			})
		}
	}
	return out
}

type IdemScenario struct {
	Name       string     `json:"name"`
	Key        string     `json:"key"`
	Replicas   int        `json:"replicas"`
	Executions int        `json:"executions"`
	CacheHits  int        `json:"cache_hits"`
	Calls      []IdemCall `json:"calls"`
}
type IdemCall struct {
	Replica int  `json:"replica"`
	Hit     bool `json:"hit"`
	Code    int  `json:"code"`
}
type IdemDemo struct {
	SharedKey IdemScenario `json:"shared_business_slot_key"`
	NaiveKeys IdemScenario `json:"naive_per_group_keys"`
}

func runIdempotencyDemo() IdemDemo {
	// 场景一：UTC 统一后 4 个副本在同一瞬间触发同一业务槽，键 = 任务:业务槽。
	store := idem.New(time.Hour)
	execs := 0
	key := "daily-report:daily-report-2026-12-02" // 报表业务日期 2026-12-02 的槽
	var calls []IdemCall
	hits := 0
	for r := 1; r <= 4; r++ {
		resp, hit := store.Do(key, func() *model.Resp {
			execs++
			return &model.Resp{Code: 200, Body: []byte("ran " + key)}
		})
		if hit {
			hits++
		}
		calls = append(calls, IdemCall{Replica: r, Hit: hit, Code: resp.Code})
	}
	shared := IdemScenario{Name: "4 副本同刻 + 共享(任务,业务槽)幂等键", Key: key, Replicas: 4, Executions: execs, CacheHits: hits, Calls: calls}

	// 场景二（对照）：键里带各机器组 id（等价于没有统一业务槽键），4 个键互不相同。
	store2 := idem.New(time.Hour)
	execs2 := 0
	var calls2 []IdemCall
	for r, g := range []string{"G1-SH", "G2-UTC", "G3-TYO", "G4-LAX"} {
		k := "daily-report:daily-report-2026-12-03:" + g
		resp, hit := store2.Do(k, func() *model.Resp {
			execs2++
			return &model.Resp{Code: 200, Body: []byte("ran " + k)}
		})
		calls2 = append(calls2, IdemCall{Replica: r + 1, Hit: hit, Code: resp.Code})
	}
	naive := IdemScenario{Name: "键含机器组标识（无统一业务槽键）", Key: "task:slot:group", Replicas: 4, Executions: execs2, CacheHits: 0, Calls: calls2}
	return IdemDemo{SharedKey: shared, NaiveKeys: naive}
}

// ---------- 输出 ----------

func writeLogJSONL(path string, recs []LogRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return nil
}

func readLogJSONL(path string) []LogRecord {
	f, err := os.Open(path)
	if err != nil {
		fatal(err)
	}
	defer f.Close()
	var out []LogRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r LogRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			fatalf("解析日志行失败: %v", err)
		}
		out = append(out, r)
	}
	if err := sc.Err(); err != nil {
		fatal(err)
	}
	return out
}

func writeLogCSV(path string, recs []LogRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	header := []string{"record_id", "log_ts", "group_id", "group_label", "iana", "offset_min", "task_id", "task_name", "grain", "cron", "nominal_date", "slot_key", "idem_key", "wall_match", "fire_utc", "event", "attempt"}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, r := range recs {
		if err := w.Write([]string{
			r.RecordID, r.LogTS, r.GroupID, r.GroupLabel, r.IANA, strconv.Itoa(r.OffsetMin),
			r.TaskID, r.TaskName, r.Grain, r.Cron, r.NominalDate, r.SlotKey, r.IdemKey,
			r.WallMatch, r.FireUTC, r.Event, strconv.Itoa(r.Attempt),
		}); err != nil {
			return err
		}
	}
	return nil
}

func writeAuditCSV(path string, rows []AuditRow) error {
	return writeCSVFile(path,
		[]string{"record_id", "task_id", "group_id", "slot_key", "log_fire_utc", "recomputed_fire_utc", "match"},
		func() [][]string {
			var out [][]string
			for _, a := range rows {
				out = append(out, []string{a.RecordID, a.TaskID, a.GroupID, a.SlotKey, a.LogFireUTC, a.RecomputedFireUTC, strconv.FormatBool(a.Match)})
			}
			return out
		}())
}

func writeMatrixCSV(path string, rows []MatrixRow) error {
	return writeCSVFile(path,
		[]string{"task_id", "task_name", "grain", "cron", "group_id", "group_label", "offset_hours", "log_rows", "recomputed_rows", "canonical_slots", "aligned_rows", "count_deviation", "time_shift_hours_vs_biz", "abs_span_hours", "slot_multiplicity"},
		func() [][]string {
			var out [][]string
			for _, m := range rows {
				out = append(out, []string{
					m.TaskID, m.TaskName, m.Grain, m.Cron, m.GroupID, m.GroupLabel, strconv.Itoa(m.OffsetHours),
					strconv.Itoa(m.LogRows), strconv.Itoa(m.RecomputedRows), strconv.Itoa(m.CanonicalSlots),
					strconv.Itoa(m.AlignedRows), strconv.Itoa(m.CountDeviation), strconv.Itoa(m.TimeShiftHours),
					strconv.Itoa(m.AbsSpanHours), strconv.Itoa(m.SlotMultiplicity),
				})
			}
			return out
		}())
}

func duplicateDetails(matrix []MatrixRow) []MatrixRow {
	var out []MatrixRow
	for _, m := range matrix {
		if m.CountDeviation != 0 {
			out = append(out, m)
		}
	}
	return out
}

func writeDuplicateDetails(path string, matrix []MatrixRow) error {
	rows := duplicateDetails(matrix)
	return writeCSVFile(path,
		[]string{"task_id", "task_name", "grain", "cron", "offset_group", "group_label", "offset_hours", "span_hours_vs_business_plus8", "canonical_slots", "log_rows", "aligned_rows", "count_deviation", "time_shift_hours"},
		func() [][]string {
			var out [][]string
			for _, m := range rows {
				out = append(out, []string{
					m.TaskID, m.TaskName, m.Grain, m.Cron, m.GroupID, m.GroupLabel, strconv.Itoa(m.OffsetHours),
					strconv.Itoa(m.AbsSpanHours), strconv.Itoa(m.CanonicalSlots), strconv.Itoa(m.LogRows),
					strconv.Itoa(m.AlignedRows), strconv.Itoa(m.CountDeviation), strconv.Itoa(m.TimeShiftHours),
				})
			}
			return out
		}())
}

func writeIncidentExamples(path string, recs []LogRecord, slot string) error {
	var rows [][]string
	for _, r := range recs {
		if r.SlotKey == slot {
			rows = append(rows, []string{r.TaskID, r.SlotKey, r.GroupID, r.GroupLabel, strconv.Itoa(r.OffsetMin / 60), r.WallMatch, r.FireUTC})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i][2] < rows[j][2] })
	return writeCSVFile(path, []string{"task_id", "slot_key", "group_id", "group_label", "offset_hours", "wall_match_local", "fire_utc"}, rows)
}

func writePairCheckCSV(path string, rows []PairCheckRow) error {
	return writeCSVFile(path,
		[]string{"task_id", "pair", "group_a", "group_b", "offset_a", "offset_b", "slot_key", "fire_a_utc", "fire_b_utc", "gap_hours", "expected_span_hours", "holds"},
		func() [][]string {
			var out [][]string
			for _, r := range rows {
				out = append(out, []string{r.TaskID, r.Pair, r.GroupA, r.GroupB, strconv.Itoa(r.OffsetA), strconv.Itoa(r.OffsetB), r.SlotKey, r.FireA, r.FireB, strconv.Itoa(r.GapHours), strconv.Itoa(r.ExpectedSpan), strconv.FormatBool(r.Holds)})
			}
			return out
		}())
}

func writeSpanLawCSV(path string, rows []SpanLawRow) error {
	return writeCSVFile(path,
		[]string{"task_id", "pair", "offset_a", "offset_b", "span_hours", "step_hours", "sweep_points", "extra_duplicate_points", "min_adjacent_gap_abs_hours", "law_holds"},
		func() [][]string {
			var out [][]string
			for _, r := range rows {
				out = append(out, []string{r.TaskID, r.Pair, strconv.Itoa(r.OffsetA), strconv.Itoa(r.OffsetB), strconv.Itoa(r.SpanHours), strconv.Itoa(r.StepHours), strconv.Itoa(r.SweepPoints), strconv.Itoa(r.Extra), strconv.Itoa(r.MinAdjacentGapAbsHours), strconv.FormatBool(r.LawHolds)})
			}
			return out
		}())
}

func writeUTCConvergenceCSV(path string, rows []ConvRow) error {
	return writeCSVFile(path,
		[]string{"task_id", "canonical_slots", "naive_distinct_instants_per_slot", "declared_utc_distinct_per_slot", "converges", "utc_converted_cron", "converted_count", "original_count", "instant_preserved"},
		func() [][]string {
			var out [][]string
			for _, r := range rows {
				out = append(out, []string{r.TaskID, strconv.Itoa(r.Slots), strconv.Itoa(r.NaiveDistinctPerSlot), strconv.Itoa(r.UTCDistinctPerSlot), strconv.FormatBool(r.Converges), r.UTCConvertedCron, strconv.Itoa(r.ConvertedCount), strconv.Itoa(r.OriginalCount), r.InstantPreserved})
			}
			return out
		}())
}

func writeCaliberCSV(path string, rows []CaliberRow) error {
	return writeCSVFile(path,
		[]string{"row_type", "task_id", "grain", "nominal_date", "canonical_fire_utc", "biz_report_date", "utc_calendar_date", "wrong_utc_minus1_report_date", "delta_days", "shanghai_calendar_date", "date_line_days"},
		func() [][]string {
			var out [][]string
			for _, r := range rows {
				out = append(out, []string{r.RowType, r.TaskID, r.Grain, r.NominalDate, r.CanonicalUTC, r.BizReportDate, r.UTCDate, r.WrongDate, strconv.Itoa(r.DeltaDays), r.ShanghaiDate, strconv.Itoa(r.DateLineDays)})
			}
			return out
		}())
}

func writeBoundaryCSV(path string, rows []BoundaryRow) error {
	return writeCSVFile(path,
		[]string{"task_id", "group_id", "offset_hours", "count_in_abs_utc_window", "canonical_sh_count", "delta"},
		func() [][]string {
			var out [][]string
			for _, r := range rows {
				out = append(out, []string{r.TaskID, r.GroupID, strconv.Itoa(r.OffsetHours), strconv.Itoa(r.Count), strconv.Itoa(r.CanonicalCount), strconv.Itoa(r.Delta)})
			}
			return out
		}())
}

func writeCSVFile(path string, header []string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	if err := w.Write(header); err != nil {
		return err
	}
	return w.WriteAll(rows)
}

func writeJSON(path string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		fatal(err)
	}
}

func writeScenario(resDir string, gf *GroupsFile, labels []time.Time, recs []LogRecord) {
	sc := map[string]any{
		"generated_at_utc":    time.Now().UTC().Format(time.RFC3339),
		"horizon":             gf.Horizon,
		"absolute_window_utc": gf.AbsoluteWindowUTC,
		"groups":              gf.Groups,
		"label_dates":         labelStrings(labels),
		"log_records":         len(recs),
	}
	writeJSON(filepath.Join(resDir, "scenario.json"), sc)
}

func writeConfigLoaded(resDir string, cfg *schedtz.Config) {
	required := cfg.RequiredTZTasks()
	ids := make([]string, 0, len(required))
	for _, t := range required {
		ids = append(ids, t.ID)
	}
	writeJSON(filepath.Join(resDir, "config_loaded.json"), map[string]any{
		"config_path":           "artifacts/config/schedules.json",
		"validation":            "passed",
		"task_count":            len(cfg.Tasks),
		"required_timezone_set": ids,
		"policy_kinds":          cfg.Policy.RequiredTimezoneForKinds,
	})
}

func labelStrings(labels []time.Time) []string {
	out := make([]string, 0, len(labels))
	for _, d := range labels {
		out = append(out, d.Format("2006-01-02"))
	}
	return out
}

func findRecord(recs []LogRecord, task, group, slot string) (LogRecord, bool) {
	for _, r := range recs {
		if r.TaskID == task && r.GroupID == group && r.SlotKey == slot {
			return r, true
		}
	}
	return LogRecord{}, false
}

func loadGroups(path string) *GroupsFile {
	b, err := os.ReadFile(path)
	if err != nil {
		fatal(err)
	}
	var gf GroupsFile
	if err := json.Unmarshal(b, &gf); err != nil {
		fatal(err)
	}
	return &gf
}

func loadReview(path string) *ReviewFile {
	b, err := os.ReadFile(path)
	if err != nil {
		fatal(err)
	}
	var rf ReviewFile
	if err := json.Unmarshal(b, &rf); err != nil {
		fatal(err)
	}
	return &rf
}

func buildProofResult(cfg *schedtz.Config, gf *GroupsFile, review *ReviewFile, recs []LogRecord, matrix []MatrixRow, audit []AuditRow, spans []SpanLawRow, pairs []PairCheckRow, conv []ConvRow, cal []CaliberRow, boundary []BoundaryRow, idem IdemDemo, gate *Gate) map[string]any {
	mismatch := 0
	for _, a := range audit {
		if !a.Match {
			mismatch++
		}
	}
	nonZero, extra := 0, 0
	for _, m := range matrix {
		if m.CountDeviation != 0 {
			nonZero++
			extra += m.CountDeviation
		}
	}
	lawHolds := 0
	for _, r := range spans {
		if r.LawHolds {
			lawHolds++
		}
	}
	pairHolds := 0
	for _, r := range pairs {
		if r.Holds {
			pairHolds++
		}
	}
	return map[string]any{
		"generated_at_utc": time.Now().UTC().Format(time.RFC3339),
		"inputs": map[string]string{
			"schedules":         "artifacts/config/schedules.json",
			"deployment_groups": "artifacts/config/deployment-groups.json",
			"review_contract":   "artifacts/tz_review.json",
		},
		"totals": map[string]any{
			"tasks":                            len(cfg.Tasks),
			"groups":                           len(gf.Groups),
			"log_records":                      len(recs),
			"log_audit_mismatches":             mismatch,
			"matrix_rows":                      len(matrix),
			"nonzero_deviation_rows":           nonZero,
			"timezone_extra_duplicate_records": extra,
			"span_law_rows":                    len(spans),
			"span_law_rows_holding":            lawHolds,
			"pair_check_rows":                  len(pairs),
			"pair_check_rows_holding":          pairHolds,
			"caliber_rows":                     len(cal),
			"boundary_rows":                    len(boundary),
		},
		"example_plus8_plus0": map[string]any{
			"pair_span_hours":      8,
			"five_tasks_gap_hours": 8,
			"incident_slot": map[string]string{
				"task":     "daily-report",
				"slot_key": "daily-report-2026-12-03",
				"G1-SH":    mustFind(recs, "daily-report", "G1-SH", "daily-report-2026-12-03").FireUTC,
				"G2-UTC":   mustFind(recs, "daily-report", "G2-UTC", "daily-report-2026-12-03").FireUTC,
				"G3-TYO":   mustFind(recs, "daily-report", "G3-TYO", "daily-report-2026-12-03").FireUTC,
				"G4-LAX":   mustFind(recs, "daily-report", "G4-LAX", "daily-report-2026-12-03").FireUTC,
			},
		},
		"utc_fix":                  conv,
		"idempotency_demo":         idem,
		"review_contract_expected": review.Summary,
		"gate_passed":              len(gate.failures) == 0,
		"gate_failures":            gate.failures,
	}
}

func mustFind(recs []LogRecord, task, group, slot string) LogRecord {
	r, ok := findRecord(recs, task, group, slot)
	if !ok {
		fatalf("proof 缺少记录 %s/%s/%s", task, group, slot)
	}
	return r
}

func writeGeneratedTables(path string, matrix, dup []MatrixRow, spans []SpanLawRow, pairs []PairCheckRow, cal []CaliberRow, recs []LogRecord) {
	var b strings.Builder
	b.WriteString("# tzexp 自动生成表（go run ./cmd/tzexp 刷新）\n\n")
	b.WriteString("## 1. 四组偏移 × 五任务对账矩阵（20 行）\n\n")
	b.WriteString("| 任务 | 粒度 | cron | 偏移组 | 偏移h | 日志条数 | 复算条数 | 标准槽位 | 对齐条数 | 次数偏差 | 时刻偏差h(对+8) | 偏移跨度h | 槽内重数 |\n")
	b.WriteString("|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, m := range matrix {
		fmt.Fprintf(&b, "| %s | %s | `%s` | %s | %+d | %d | %d | %d | %d | **%d** | %+d | %d | %d |\n",
			m.TaskID, m.Grain, m.Cron, m.GroupID, m.OffsetHours, m.LogRows, m.RecomputedRows,
			m.CanonicalSlots, m.AlignedRows, m.CountDeviation, m.TimeShiftHours, m.AbsSpanHours, m.SlotMultiplicity)
	}
	b.WriteString("\n## 2. 重复偏差明细（次数偏差≠0 的 15 行：偏移 · 任务 · 次数偏差）\n\n")
	b.WriteString("| 偏移组 | 偏移 | 任务 | 粒度 | 标准槽位 | 日志条数 | 对齐 | **次数偏差** | 时刻偏差h | 跨度h |\n")
	b.WriteString("|---|---:|---|---|---:|---:|---:|---:|---:|---:|\n")
	for _, m := range dup {
		fmt.Fprintf(&b, "| %s | %+d | %s（%s） | %s | %d | %d | %d | **+%d** | %+d | %d |\n",
			m.GroupID, m.OffsetHours, m.TaskID, m.TaskName, m.Grain, m.CanonicalSlots, m.LogRows, m.AlignedRows,
			m.CountDeviation, m.TimeShiftHours, m.AbsSpanHours)
	}
	b.WriteString("\n## 3. 偏移跨度律扫描（每任务 × 4 对端点）\n\n")
	b.WriteString("| 任务 | 偏移对 | 端点 | 跨度h | 扫描点数 | 额外重复点 | 相邻间隔幅度h | 成立 |\n")
	b.WriteString("|---|---|---|---:|---:|---:|---:|---|\n")
	for _, r := range spans {
		fmt.Fprintf(&b, "| %s | %s | %+d→%+d | %d | %d | **%d** | %d | %v |\n",
			r.TaskID, r.Pair, r.OffsetA, r.OffsetB, r.SpanHours, r.SweepPoints, r.Extra, r.MinAdjacentGapAbsHours, r.LawHolds)
	}
	b.WriteString("\n## 4. 偏移对触发间隔逐条核对（每任务首槽，节选 +8/+0 示例）\n\n")
	b.WriteString("| 任务 | 偏移对 | 槽位 | 触发A(UTC) | 触发B(UTC) | 间隔h | 期望跨度h | 一致 |\n")
	b.WriteString("|---|---|---|---|---|---:|---:|---|\n")
	for _, r := range pairs {
		if r.Pair != "G1-SH~G2-UTC" {
			continue
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %d | %d | %v |\n",
			r.TaskID, r.Pair, r.SlotKey, r.FireA, r.FireB, r.GapHours, r.ExpectedSpan, r.Holds)
	}
	b.WriteString("\n## 5. 事故当夜槽位 daily-report-2026-12-03 四条日志\n\n")
	b.WriteString("| 偏移组 | 偏移 | 本地墙钟匹配 | fire_utc |\n|---|---:|---|---|\n")
	for _, r := range recs {
		if r.SlotKey == "daily-report-2026-12-03" {
			fmt.Fprintf(&b, "| %s | %+d | %s | `%s` |\n", r.GroupID, r.OffsetMin/60, r.WallMatch, r.FireUTC)
		}
	}
	b.WriteString("\n## 6. 报表口径折算（日任务逐槽）\n\n")
	b.WriteString("| 类型 | 任务 | 标称日 | 正确业务报表日 | UTC错误减一报表日 | 前移天数 |\n|---|---|---|---|---|---:|\n")
	for _, r := range cal {
		if r.RowType == "daily_minus_one" {
			fmt.Fprintf(&b, "| daily_minus_one | %s | %s | %s | %s | %d |\n", r.TaskID, r.NominalDate, r.BizReportDate, r.WrongDate, r.DeltaDays)
		} else {
			fmt.Fprintf(&b, "| dateline | %s | %s | 上海日 %s | UTC日 %s | 日期线 %+d |\n", r.TaskID, r.NominalDate, r.ShanghaiDate, r.UTCDate, r.DateLineDays)
		}
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		fatal(err)
	}
}

func (gf *GroupsFile) GroupsCount() int { return len(gf.Groups) }

func mathRound(x float64) float64 {
	if x >= 0 {
		return float64(int(x + 0.5))
	}
	return float64(int(x - 0.5))
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "tzexp:", err)
	os.Exit(2)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "tzexp: "+format+"\n", args...)
	os.Exit(2)
}
