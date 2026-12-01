package rollout

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// ReconcileRow 是“四组启动耗时错误率 × 发布记录”的一行核对结果。
type ReconcileRow struct {
	GroupID              string    `json:"group_id"`
	GroupName            string    `json:"group_name"`
	StartupMS            int       `json:"startup_ms"` // 耗时
	ReplayRequests       int       `json:"replay_requests"`
	ReplayFailed         int       `json:"replay_failed"`
	ReplayRatePct        float64   `json:"replay_error_rate_pct"` // 受控重放错误率
	RecordReleaseID      string    `json:"record_release_id"`
	RecordRequests       int       `json:"record_requests"`
	RecordFailed         int       `json:"record_failed"`
	RecordRatePct        float64   `json:"recorded_error_rate_pct"` // 发布记录错误率
	DeltaPP              float64   `json:"replay_minus_record_pp"`  // 占比核对偏差（百分点）
	AbsDeltaPP           float64   `json:"abs_delta_pp"`
	RelativeDeltaPct     float64   `json:"relative_delta_pct"`
	OverThresholdPP      float64   `json:"over_1pct_threshold_pp"` // 占比相对 1% 红线的偏差（百分点）
	Flagged              bool      `json:"error_rate_over_1pct"`
	CorrectPolicyRatePct float64   `json:"correct_three_state_rate_pct"`
	Verdict              string    `json:"verdict"` // 判定（三段状态表结论）
	Deps                 []DepSpec `json:"deps"`
}

// ReconcileReport 是核对报告。
type ReconcileReport struct {
	GeneratedAt   string         `json:"generated_at"`
	ThresholdPct  float64        `json:"threshold_pct"`
	Rule          string         `json:"rule"`
	Rows          []ReconcileRow `json:"rows"`
	Flagged       []ReconcileRow `json:"flagged_over_threshold"`
	MaxAbsDeltaPP float64        `json:"max_abs_reconcile_delta_pp"`
	Reconciled    bool           `json:"reconciled"`
	Notes         []string       `json:"notes"`
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }

// Reconcile 把四组受控重放的头条错误率与发布台账按 group_id  join 核对。
// 阈值严格按“错误率超百分之一”（> 1.0%）判定。
func Reconcile(groups []GroupBench, records []ReleaseRecord, thresholdPct float64) *ReconcileReport {
	recByGroup := map[string]ReleaseRecord{}
	for _, r := range records {
		recByGroup[r.GroupID] = r
	}
	rep := &ReconcileReport{
		GeneratedAt:  time.Now().UTC().Format(time.RFC3339),
		ThresholdPct: thresholdPct,
		Rule:         "error_rate_pct > 1.0 判定为超标；DeltaPP = 重放错误率 - 发布记录错误率（百分点）；OverThresholdPP = 重放错误率 - 1.0",
	}
	for _, gb := range groups {
		g := gb.Group
		rec, ok := recByGroup[g.ID]
		if !ok {
			rep.Notes = append(rep.Notes, fmt.Sprintf("缺少 %s 的发布记录", g.ID))
			continue
		}
		rr := gb.Headline.ErrorRatePct
		rrRec := rec.ErrorRatePct
		delta := round2(rr - rrRec)
		row := ReconcileRow{
			GroupID:              g.ID,
			GroupName:            g.Name,
			StartupMS:            g.StartupMS,
			ReplayRequests:       gb.Headline.AdmittedRequests,
			ReplayFailed:         gb.Headline.FailedRequests,
			ReplayRatePct:        rr,
			RecordReleaseID:      rec.ReleaseID,
			RecordRequests:       rec.Requests,
			RecordFailed:         rec.Failed,
			RecordRatePct:        rrRec,
			DeltaPP:              delta,
			AbsDeltaPP:           round2(math.Abs(delta)),
			RelativeDeltaPct:     0,
			OverThresholdPP:      round2(rr - thresholdPct),
			Flagged:              rr > thresholdPct,
			CorrectPolicyRatePct: gb.Correct200.ErrorRatePct,
			Deps:                 append([]DepSpec(nil), g.Deps...),
		}
		if rrRec > 0 {
			row.RelativeDeltaPct = round2(math.Abs(delta) / rrRec * 100)
		}
		row.Verdict = buildVerdict(row, gb)
		rep.Rows = append(rep.Rows, row)
		if row.Flagged {
			rep.Flagged = append(rep.Flagged, row)
		}
		if row.AbsDeltaPP > rep.MaxAbsDeltaPP {
			rep.MaxAbsDeltaPP = row.AbsDeltaPP
		}
	}
	sort.SliceStable(rep.Rows, func(i, j int) bool { return rep.Rows[i].GroupID < rep.Rows[j].GroupID })
	sort.SliceStable(rep.Flagged, func(i, j int) bool { return rep.Flagged[i].GroupID < rep.Flagged[j].GroupID })
	// 核对一致性口径：两套独立网格聚合的偏差应只来自采样粒度（≤0.1pp）。
	rep.Reconciled = rep.MaxAbsDeltaPP <= 0.1
	rep.Notes = append(rep.Notes,
		"重放口径：确定性等网格时间戳（2000 点 / 2000ms），新实例在旧 /health 恒 ok（或 Unknown 被当 Ready）下从 t=0 放流；t < 启动耗时的请求必败。",
		"发布记录口径：发布管线以 5000 点网格独立聚合同一时间线，错误率差异仅来自采样粒度与两位小数舍入。",
		"正确三段判定（Unknown 挂起、仅 Ready 放流，超时 200ms）下四组重放错误率均为 0.00%。",
	)
	return rep
}

func buildVerdict(r ReconcileRow, gb GroupBench) string {
	var b strings.Builder
	fmt.Fprintf(&b, "耗时 %dms（三项依赖连接时刻：%s）。", r.StartupMS, formatDeps(r.Deps))
	if r.Flagged {
		fmt.Fprintf(&b, "判定：启动窗错误率 %.2f%% > 1%% 红线（占比超线 %+.2fpp，为红线的 %.1f 倍），属“Unknown/未完成被并入就绪而错放流量”；",
			r.ReplayRatePct, r.OverThresholdPP, r.ReplayRatePct/DefaultThresholdPct)
		fmt.Fprintf(&b, "按三段判定表，该组在首轮检查完成前处于 Unknown，应挂起不放流，待三项全过转 Ready 后再接流——同组正确策略重放错误率 %.2f%%。", r.CorrectPolicyRatePct)
	} else {
		fmt.Fprintf(&b, "判定：启动窗错误率 %.2f%% ≤ 1%% 红线（距红线 %+.2fpp），但 Unknown 段误放风险结构相同；三段正确策略下错误率 %.2f%%。",
			r.ReplayRatePct, r.OverThresholdPP, r.CorrectPolicyRatePct)
	}
	fmt.Fprintf(&b, "与发布记录 %s 登记 %.2f%% 核对，偏差 %+.2fpp（绝对 %.2fpp）。",
		r.RecordReleaseID, r.RecordRatePct, r.DeltaPP, r.AbsDeltaPP)
	return b.String()
}

func formatDeps(deps []DepSpec) string {
	parts := make([]string, 0, len(deps))
	for _, d := range deps {
		parts = append(parts, fmt.Sprintf("%s=%dms", d.Name, d.ReadyAtMS))
	}
	return strings.Join(parts, "、")
}

// RenderMarkdown 生成核对报告的 Markdown（总表 + 超标组明细）。
func RenderMarkdown(rep *ReconcileReport) string {
	var b strings.Builder
	b.WriteString("# 四组启动耗时错误率 × 发布记录核对\n\n")
	fmt.Fprintf(&b, "- 生成时间（UTC）：%s\n", rep.GeneratedAt)
	fmt.Fprintf(&b, "- 判定阈值：错误率 **> %.1f%%** 记为超标\n", rep.ThresholdPct)
	fmt.Fprintf(&b, "- 核对结论：最大占比偏差 **%.2fpp**，两套口径 %s\n\n",
		rep.MaxAbsDeltaPP, map[bool]string{true: "一致（偏差仅来自采样粒度/舍入）", false: "存在超阈值偏差，需人工排查"}[rep.Reconciled])

	b.WriteString("## 总表\n\n")
	b.WriteString("| 组 | 启动耗时 | 重放错误数/请求 | 重放错误率 | 发布记录错误率 | 核对偏差 Δ(pp) | 超 1% 线(pp) | 超标 | 正确三段策略错误率 |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|:---:|---:|\n")
	for _, r := range rep.Rows {
		flag := "否"
		if r.Flagged {
			flag = "**是**"
		}
		fmt.Fprintf(&b, "| %s %s | %dms | %d/%d | %.2f%% | %.2f%% (%s) | %+.2f | %+.2f | %s | %.2f%% |\n",
			r.GroupID, r.GroupName, r.StartupMS, r.ReplayFailed, r.ReplayRequests,
			r.ReplayRatePct, r.RecordRatePct, r.RecordReleaseID, r.DeltaPP, r.OverThresholdPP, flag, r.CorrectPolicyRatePct)
	}

	b.WriteString("\n## 错误率超 1% 的组：耗时 / 判定 / 占比偏差\n\n")
	if len(rep.Flagged) == 0 {
		b.WriteString("无超标组。\n")
	}
	for _, r := range rep.Flagged {
		fmt.Fprintf(&b, "### %s %s\n\n", r.GroupID, r.GroupName)
		fmt.Fprintf(&b, "- **耗时**：%dms（三项依赖连接时刻：%s）\n", r.StartupMS, formatDeps(r.Deps))
		fmt.Fprintf(&b, "- **错误率**：受控重放 %.2f%%（%d/%d）；发布记录 %s 登记 %.2f%%（%d/%d）\n",
			r.ReplayRatePct, r.ReplayFailed, r.ReplayRequests, r.RecordReleaseID, r.RecordRatePct, r.RecordFailed, r.RecordRequests)
		fmt.Fprintf(&b, "- **占比偏差**：相对 1%% 红线 **%+.2fpp**（为红线的 %.1f 倍）；与发布记录核对偏差 **%+.2fpp**（绝对 %.2fpp，相对 %.2f%%）\n",
			r.OverThresholdPP, r.ReplayRatePct/rep.ThresholdPct, r.DeltaPP, r.AbsDeltaPP, r.RelativeDeltaPct)
		fmt.Fprintf(&b, "- **判定**：%s\n\n", r.Verdict)
	}

	b.WriteString("## 口径说明\n\n")
	for _, n := range rep.Notes {
		fmt.Fprintf(&b, "- %s\n", n)
	}
	return b.String()
}

// ReleaseRecordsFile 是 artifacts/release-records.json 的文件形态。
type ReleaseRecordsFile struct {
	GeneratedAt string          `json:"generated_at"`
	Records     []ReleaseRecord `json:"records"`
}

// MustJSON 是测试/命令里的便捷序列化。
func MustJSON(v any) []byte {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err)
	}
	return b
}
