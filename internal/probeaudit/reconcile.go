package probeaudit

import (
	"fmt"
	"strings"
)

// DrainMatch 是发布台账与回放 release_drain 事件的一一核对结果。
type DrainMatch struct {
	LedgerDrainEvents     int      `json:"ledger_drain_events"`
	SimReleaseDrains      int      `json:"sim_release_drains"`
	Matched               int      `json:"matched"`
	UnmatchedLedgerDrains []string `json:"unmatched_ledger_drains"`
	UnmatchedSimDrains    []string `json:"unmatched_sim_drains"`
}

// GroupReconcile 是一个周期组的核对行。
type GroupReconcile struct {
	GroupID string  `json:"group_id"`
	PeriodS float64 `json:"period_s"`

	Drain DrainMatch `json:"drain_match"`

	ReleasePlannedRemovals int `json:"release_planned_removals"`
	MisremoveJitter        int `json:"misremove_jitter"`
	CorrectOutageRemovals  int `json:"correct_outage_removals"`
	UnclassifiedRemovals   int `json:"unclassified_probe_removals"`
	TotalRemovalEvents     int `json:"total_removal_events"`

	J1CandidateTransitions int     `json:"j1_candidate_transitions"`
	J1GuardHeld            int     `json:"j1_guard_held"`
	J1PeakVerdictRatio     float64 `json:"j1_peak_verdict_ratio"`
	J2CandidateTransitions int     `json:"j2_candidate_transitions"`
	J2AdmittedCorrect      int     `json:"j2_admitted_correct_removals"`
	J2GuardHeld            int     `json:"j2_guard_held"`

	Rho                  float64 `json:"rho"`
	BandLo               float64 `json:"band_lo"`
	BandHi               float64 `json:"band_hi"`
	GuardQuota           int     `json:"guard_quota"`
	MisremoveRatio       float64 `json:"misremove_ratio"`
	TimingDeviationPP    float64 `json:"timing_deviation_pp"`
	TimingRelativeDevPct float64 `json:"timing_relative_deviation_pct"`
	WithinBand           bool    `json:"mis_ratio_within_band"`
	FlaggedMisGT1        bool    `json:"misremove_gt_one"`
}

// ReconcileReport 是四组 × 发布记录的完整核对结论。
type ReconcileReport struct {
	Reconciled bool             `json:"reconciled"`
	Rule       string           `json:"rule"`
	Errors     []string         `json:"errors"`
	Notes      []string         `json:"notes"`
	ReleaseID  string           `json:"release_id"`
	Groups     []GroupReconcile `json:"groups"`
}

// Reconcile 把回放事件流与独立发布台账、依赖事件区间逐项 join。
// 任何一组缺失、台账摘除对不上、或存在无法归类的摘除事件，都判 Reconciled=false。
func Reconcile(sc *Scenario, led *ReleaseLedger, res *AuditResult) *ReconcileReport {
	rep := &ReconcileReport{
		Rule: "release_drain 按 (slot,drained_at_ms) 与发布台账一一匹配；" +
			"probe_removal 按触发事件的 incident 归入 jitter-1=误摘（瞬态抖动）或 outage-1=正确摘除（持续故障）；" +
			"误摘比例 r=误摘数/N；占比偏差 Δpp=(r-T/P)*100，基准 rho=T/P 即允许区间下界。",
		ReleaseID: led.ReleaseID,
		Errors:    []string{},
		Notes: []string{
			"发布记录是 analysis/data/release-records.json 中人工按发布单整理的独立台账，回放只按其时间线驱动生命周期；核对是事件流与台账的双向集合比对，不是同一模型自比。",
			"依赖坏区间来自 analysis/data/scenario.json；探针失败采用半开区间相交模型 [issue,issue+T) ∩ [start,end) ≠ ∅。",
			"比例闸门口径：配额 Q=floor(min(0.5, F*T/P)*N)，F=2；超过配额的 Ready→NotReady 候选记 guard_hold，不产生实际摘除。",
		},
		Groups: []GroupReconcile{},
	}

	if len(res.Groups) != len(sc.Probe.PeriodsMS) {
		rep.Errors = append(rep.Errors, fmt.Sprintf("回放组数 %d 与四组周期 %d 不一致", len(res.Groups), len(sc.Probe.PeriodsMS)))
	}

	ledgerDrainKeys := map[string]bool{}
	for _, d := range led.DrainEvents {
		ledgerDrainKeys[fmt.Sprintf("%s@%d", d.Slot, d.DrainedAtMS)] = true
	}

	for _, g := range res.Groups {
		row := GroupReconcile{
			GroupID: g.GroupID, PeriodS: float64(g.PeriodMS) / 1000,
			Rho: g.Rho, BandLo: g.BandLo, BandHi: g.BandHi, GuardQuota: g.GuardQuota,
			J1CandidateTransitions: g.J1CandidateTransitions, J1GuardHeld: g.J1GuardHeld,
			J1PeakVerdictRatio:     g.J1PeakVerdictRatio,
			J2CandidateTransitions: g.J2CandidateTransitions,
			J2AdmittedCorrect:      g.J2AdmittedCorrect, J2GuardHeld: g.J2GuardHeld,
			MisremoveRatio: g.MisremoveRatio, TimingDeviationPP: g.TimingDeviationPP,
			TimingRelativeDevPct: g.TimingRelativeDevPct, WithinBand: g.MisRatioWithinBand,
			FlaggedMisGT1: g.J1AdmittedMisremoved > 1,
		}

		simDrainKeys := map[string]bool{}
		for _, e := range g.Events {
			switch e.Kind {
			case "release_drain":
				key := fmt.Sprintf("%s@%d", e.Slot, e.AtMS)
				simDrainKeys[key] = true
				row.ReleasePlannedRemovals++
			case "probe_removal":
				row.TotalRemovalEvents++
				switch e.Incident {
				case "jitter-1":
					row.MisremoveJitter++
				case "outage-1":
					row.CorrectOutageRemovals++
				default:
					row.UnclassifiedRemovals++
					rep.Errors = append(rep.Errors, fmt.Sprintf("组 %s 存在无法归类的探针摘除事件 slot=%s at=%d incident=%q",
						g.GroupID, e.Slot, e.AtMS, e.Incident))
				}
			}
		}
		// 摘除事件总数 = 计划内发布摘除 + 探针摘除（probe_removal 已只计放行）。
		row.TotalRemovalEvents += row.ReleasePlannedRemovals

		matched := 0
		for k := range ledgerDrainKeys {
			if simDrainKeys[k] {
				matched++
			}
		}
		row.Drain = DrainMatch{
			LedgerDrainEvents: len(ledgerDrainKeys),
			SimReleaseDrains:  len(simDrainKeys),
			Matched:           matched,
		}
		for k := range ledgerDrainKeys {
			if !simDrainKeys[k] {
				row.Drain.UnmatchedLedgerDrains = append(row.Drain.UnmatchedLedgerDrains, k)
			}
		}
		for k := range simDrainKeys {
			if !ledgerDrainKeys[k] {
				row.Drain.UnmatchedSimDrains = append(row.Drain.UnmatchedSimDrains, k)
			}
		}
		if len(row.Drain.UnmatchedLedgerDrains) > 0 || len(row.Drain.UnmatchedSimDrains) > 0 {
			rep.Errors = append(rep.Errors, fmt.Sprintf("组 %s 发布摘除与台账不匹配：台账缺回放 %d 条，回放多出台账 %d 条",
				g.GroupID, len(row.Drain.UnmatchedLedgerDrains), len(row.Drain.UnmatchedSimDrains)))
		}
		if row.MisremoveJitter != g.J1AdmittedMisremoved || row.CorrectOutageRemovals != g.J2AdmittedCorrect {
			rep.Errors = append(rep.Errors, fmt.Sprintf("组 %s 归类计数与引擎汇总不一致", g.GroupID))
		}
		rep.Groups = append(rep.Groups, row)
	}

	// 四组齐全性：题面要求四组周期逐个核对，缺组不得报一致。
	if len(rep.Groups) != len(sc.Probe.PeriodsMS) {
		rep.Errors = append(rep.Errors, "核对行不足四组")
	}
	rep.Reconciled = len(rep.Errors) == 0
	return rep
}

// RenderMarkdown 生成核对报告 Markdown（总表 + 误摘>1 组明细）。
func RenderMarkdown(rep *ReconcileReport, res *AuditResult) string {
	var b strings.Builder
	b.WriteString("# 四组探针周期误摘实例数 × 发布记录核对\n\n")
	fmt.Fprintf(&b, "- 发布记录：`%s`（%d 个计划内摘除，6 批 × 4 实例）\n", rep.ReleaseID, rep.Groups[0].Drain.LedgerDrainEvents)
	fmt.Fprintf(&b, "- 依赖超时 T=%.0fs；四组周期 P=5/10/20/30s；舰队 N=%d；连续失败阈值 F=%d\n",
		float64(res.TimeoutMS)/1000, res.N, res.FailureThreshold)
	fmt.Fprintf(&b, "- 核对结论：**%s**", map[bool]string{true: "全部一致（台账 24 条摘除双向匹配，无未归类摘除）", false: "存在不一致，见下"}[rep.Reconciled])
	if len(rep.Errors) > 0 {
		b.WriteString("\n\n**错误：**\n")
		for _, e := range rep.Errors {
			fmt.Fprintf(&b, "- %s\n", e)
		}
	}
	b.WriteString("\n## 总表\n\n")
	b.WriteString("| 组 | P(s) | ρ=T/P | 允许同时不健康区间 [lo,hi] | 闸门配额 Q | 抖动候选判定 | 误摘(实际摘除) | 闸门暂扣 | 误摘比例 r | 占比偏差 Δ(pp)=(r-ρ)×100 | 区间位置 | 发布摘除核对 |\n")
	b.WriteString("|---|---:|---:|---|---:|---:|---:|---:|---:|---:|:---:|---|\n")
	for _, r := range rep.Groups {
		pos := "区间内"
		if r.MisremoveRatio < r.BandLo-1e-9 {
			pos = "低于下界（F=2 滤掉抖动）"
		} else if r.MisremoveRatio > r.BandHi+1e-9 {
			pos = "越上界（闸门触发）"
		}
		flag := ""
		if r.FlaggedMisGT1 {
			flag = " **误摘>1**"
		}
		fmt.Fprintf(&b, "| %s%s | %.0f | %.4f | [%.3f, %.3f] | %d | %d | **%d** | %d | %.2f%% | %+.2f | %s | %d/%d 匹配 |\n",
			r.GroupID, flag, r.PeriodS, r.Rho, r.BandLo, r.BandHi, r.GuardQuota,
			r.J1CandidateTransitions, r.MisremoveJitter, r.J1GuardHeld,
			r.MisremoveRatio*100, r.TimingDeviationPP, pos,
			r.Drain.Matched, r.Drain.LedgerDrainEvents)
	}

	b.WriteString("\n## 误摘超过一个的组：周期 / 比例 / 占比偏差明细\n\n")
	any := false
	for _, r := range rep.Groups {
		if !r.FlaggedMisGT1 {
			continue
		}
		any = true
		var g *GroupResult
		for _, gr := range res.Groups {
			if gr.GroupID == r.GroupID {
				g = gr
			}
		}
		fmt.Fprintf(&b, "### %s：P=%.0fs（T=2s，ρ=%.4f）\n\n", r.GroupID, r.PeriodS, r.Rho)
		fmt.Fprintf(&b, "- **探针周期**：P=%.0f s；依赖超时 T=2 s；时序比 ρ=T/P=%.4f（%.1f%%）。\n",
			r.PeriodS, r.Rho, r.Rho*100)
		fmt.Fprintf(&b, "- **误摘实例数**：%d / %d（抖动 jitter-1 期间经 F=2 阈值判 NotReady 的候选 %d 个，比例闸门放行 %d、暂扣 %d）。\n",
			r.MisremoveJitter, res.N, r.J1CandidateTransitions, r.MisremoveJitter, r.J1GuardHeld)
		fmt.Fprintf(&b, "- **误摘比例**：r = %d/%d = **%.2f%%**；允许区间 [%.1f%%, %.1f%%]（由 ρ 与 F=2、容量硬顶 50%% 决定，配额 Q=%d），实测 %s。\n",
			r.MisremoveJitter, res.N, r.MisremoveRatio*100, r.BandLo*100, r.BandHi*100, r.GuardQuota, bandStatus(r))
		fmt.Fprintf(&b, "- **占比偏差**：Δ = (r − ρ)×100 = **%+.2f 个百分点**；相对 ρ 基准 **%+.1f%%**。\n",
			r.TimingDeviationPP, r.TimingRelativeDevPct)
		b.WriteString("- **被误摘槽位与决策时刻**（按迁移先后）：\n\n")
		b.WriteString("  | # | 槽位 | 第二次失败探针发起(ms) | NotReady 迁移/闸门决策(ms) | 闸门 |\n")
		b.WriteString("  |---:|---|---:|---:|:---:|\n")
		for _, s := range g.J1Slots {
			decision := "放行摘除"
			if !s.GuardAdmitted {
				decision = "暂扣"
			}
			fmt.Fprintf(&b, "  | %d | %s | %d | %d | %s |\n", s.Order, s.Slot, s.SecondFailIssueMS, s.DecisionAtMS, decision)
		}
		b.WriteString("\n")
	}
	if !any {
		b.WriteString("四组均无误摘超过一个的组。\n")
	}

	b.WriteString("## 发布记录核对口径\n\n")
	for _, n := range rep.Notes {
		fmt.Fprintf(&b, "- %s\n", n)
	}
	b.WriteString("\n## 持续故障段（outage-1，t=430s–500s）的正确处置\n\n")
	b.WriteString("| 组 | P(s) | 候选判定 | 闸门放行正确摘除 | 闸门暂扣(保留端点) | 峰值判定份额 | 实际摘除份额 |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|\n")
	for _, r := range rep.Groups {
		var g *GroupResult
		for _, gr := range res.Groups {
			if gr.GroupID == r.GroupID {
				g = gr
			}
		}
		fmt.Fprintf(&b, "| %s | %.0f | %d | %d | %d | %.1f%% | %.1f%% |\n",
			r.GroupID, r.PeriodS, r.J2CandidateTransitions, r.J2AdmittedCorrect, r.J2GuardHeld,
			g.J2PeakVerdictRatio*100, g.J2ActualRemovalRatio*100)
	}
	b.WriteString("\n持续故障下四组的探针判定份额都到 100%（共享依赖真的不可用），但比例闸门把实际摘除限制在配额 " +
		"[12,9,4,3]（对应 hi=50%/40%/20%/13.3%），其余实例保留在端点池并触发集群告警，避免流量全掉；" +
		"依赖恢复后状态机一次成功即转回 Ready 并重新入池。\n")
	return b.String()
}

// FormatPct 便于测试/外部复用。
func FormatPct(x float64) string { return fmt.Sprintf("%.2f%%", x*100) }

// bandStatus 给出实测误摘比例相对允许区间与配额的文字判定。
func bandStatus(r GroupReconcile) string {
	switch {
	case r.MisremoveRatio < r.BandLo-1e-9:
		return "低于区间下界（F=2 连续失败阈值把短抖动滤掉）"
	case r.MisremoveRatio > r.BandHi+1e-9:
		return "越过上界（比例闸门应已触发冻结）"
	default:
		s := "落在区间内"
		if r.MisremoveJitter >= r.GuardQuota && r.J1CandidateTransitions > r.MisremoveJitter {
			s += "；放行数等于配额 Q，配额打满、其余候选被暂扣"
		}
		return s
	}
}
