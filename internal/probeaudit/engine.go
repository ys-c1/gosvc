package probeaudit

import (
	"fmt"
	"math"
	"sort"
	"time"

	"gosvc/internal/health"
)

// ProbeOutcome 是一次探针发起的原始结果（JSONL 落盘，供独立 Python 复核）。
type ProbeOutcome struct {
	GroupID    string `json:"group_id"`
	PeriodMS   int64  `json:"period_ms"`
	Slot       string `json:"slot"`
	SlotIndex  int    `json:"slot_index"`
	Generation string `json:"generation"`
	IssueAtMS  int64  `json:"issue_at_ms"`
	DoneAtMS   int64  `json:"done_at_ms"`
	Fail       bool   `json:"fail"`
	Incident   string `json:"incident,omitempty"`
	FailReason string `json:"fail_reason,omitempty"`
}

// AuditEvent 是回放中的一条审计事件（生命周期/状态迁移/闸门决策）。
type AuditEvent struct {
	AtMS           int64   `json:"at_ms"`
	GroupID        string  `json:"group_id"`
	Slot           string  `json:"slot"`
	Kind           string  `json:"kind"`
	Detail         string  `json:"detail,omitempty"`
	From           string  `json:"from,omitempty"`
	To             string  `json:"to,omitempty"`
	Incident       string  `json:"incident,omitempty"`
	Admit          *bool   `json:"admit,omitempty"`
	UnhealthyRatio float64 `json:"unhealthy_ratio,omitempty"`
	Quota          int     `json:"quota,omitempty"`
}

// SlotIncidentDetail 是某个事件簇中单个槽位的摘除明细（报告要求逐组列出）。
type SlotIncidentDetail struct {
	Order             int    `json:"order"`
	Slot              string `json:"slot"`
	TransitionAtMS    int64  `json:"transition_at_ms"`
	SecondFailIssueMS int64  `json:"second_fail_issue_ms"`
	GuardAdmitted     bool   `json:"guard_admitted"`
	DecisionAtMS      int64  `json:"decision_at_ms"`
}

// GroupResult 是一个探针周期组的完整回放结果。
type GroupResult struct {
	GroupID    string  `json:"group_id"`
	PeriodMS   int64   `json:"period_ms"`
	TimeoutMS  int64   `json:"timeout_ms"`
	Rho        float64 `json:"rho"`
	BandLo     float64 `json:"band_lo"`
	BandHi     float64 `json:"band_hi"`
	GuardQuota int     `json:"guard_quota"`

	ReleaseDrainEvents int `json:"release_drain_events"`
	ReadyAddEvents     int `json:"ready_add_events"`

	J1CandidateTransitions int                  `json:"j1_candidate_transitions"`
	J1AdmittedMisremoved   int                  `json:"j1_admitted_misremoved"`
	J1GuardHeld            int                  `json:"j1_guard_held"`
	J1PeakVerdictRatio     float64              `json:"j1_peak_verdict_ratio"`
	J1ActualRemovalRatio   float64              `json:"j1_actual_removal_ratio"`
	MisremoveRatio         float64              `json:"misremove_ratio"`
	TimingDeviationPP      float64              `json:"timing_deviation_pp"`
	TimingRelativeDevPct   float64              `json:"timing_relative_deviation_pct"`
	MisRatioWithinBand     bool                 `json:"mis_ratio_within_band"`
	J1Slots                []SlotIncidentDetail `json:"j1_slots"`

	J2CandidateTransitions int                  `json:"j2_candidate_transitions"`
	J2AdmittedCorrect      int                  `json:"j2_admitted_correct_removals"`
	J2GuardHeld            int                  `json:"j2_guard_held"`
	J2PeakVerdictRatio     float64              `json:"j2_peak_verdict_ratio"`
	J2ActualRemovalRatio   float64              `json:"j2_actual_removal_ratio"`
	J2Slots                []SlotIncidentDetail `json:"j2_slots"`

	Events []AuditEvent `json:"events"`
}

// AuditResult 是四组回放的总结果。
type AuditResult struct {
	GeneratedAt      string         `json:"generated_at"`
	ScenarioID       string         `json:"scenario_id"`
	N                int            `json:"instances"`
	TimeoutMS        int64          `json:"timeout_ms"`
	FailureThreshold int            `json:"failure_threshold"`
	SuccessThreshold int            `json:"success_threshold"`
	Groups           []*GroupResult `json:"groups"`
	Outcomes         []ProbeOutcome `json:"-"`
}

type slotRuntime struct {
	slot      string
	idx       int
	gen       string
	member    bool
	state     *health.ProbeState
	bornAt    int64
	warmUntil int64
}

type simEvent struct {
	at   int64
	kind string // release_drain | generation_born | probe_obs
	slot string
	out  *ProbeOutcome
}

// Run 对四组周期逐一做确定性回放。
func Run(sc *Scenario, led *ReleaseLedger, generatedAt time.Time) *AuditResult {
	res := &AuditResult{
		GeneratedAt:      generatedAt.UTC().Format(time.RFC3339),
		ScenarioID:       sc.ScenarioID,
		N:                sc.Fleet.Instances,
		TimeoutMS:        sc.Probe.TimeoutMS,
		FailureThreshold: sc.Fleet.FailureThreshold,
		SuccessThreshold: sc.Fleet.SuccessThreshold,
	}

	addBySlot := map[string]LedgerAdd{}
	for _, a := range led.AddEvents {
		addBySlot[a.Slot] = a
	}
	drainBySlot := map[string]LedgerDrain{}
	for _, d := range led.DrainEvents {
		drainBySlot[d.Slot] = d
	}

	for gi, P := range sc.Probe.PeriodsMS {
		gid := sc.Probe.GroupIDs[gi]
		if gid == "" {
			gid = fmt.Sprintf("P%d", P/1000)
		}
		pol := health.ProbePolicy{
			Period:           time.Duration(P) * time.Millisecond,
			Timeout:          time.Duration(sc.Probe.TimeoutMS) * time.Millisecond,
			FailureThreshold: sc.Fleet.FailureThreshold,
			SuccessThreshold: sc.Fleet.SuccessThreshold,
		}
		rho, lo, hi := health.AllowedBand(pol)
		guard := health.NewRatioGuard(sc.Fleet.Instances, pol)

		g := &GroupResult{
			GroupID: gid, PeriodMS: P, TimeoutMS: sc.Probe.TimeoutMS,
			Rho: rho, BandLo: lo, BandHi: hi, GuardQuota: guard.Quota,
			J1Slots: []SlotIncidentDetail{}, J2Slots: []SlotIncidentDetail{},
			Events: []AuditEvent{},
		}

		rts := make(map[string]*slotRuntime, sc.Fleet.Instances)
		var order []string
		for i := 0; i < sc.Fleet.Instances; i++ {
			id := sc.SlotID(i)
			order = append(order, id)
			rts[id] = &slotRuntime{slot: id, idx: i, member: true} // 旧代初始在池
		}

		var events []simEvent
		// 发布台账驱动生命周期事件（计划内摘除/新代出生）。
		for _, id := range order {
			d := drainBySlot[id]
			a := addBySlot[id]
			events = append(events,
				simEvent{at: d.DrainedAtMS, kind: "release_drain", slot: id},
				simEvent{at: a.BornAtMS, kind: "generation_born", slot: id},
			)
		}
		// 新代探针原始结果（旧代在发布窗口内被计划摘除，且故障事件都在发布结束后）。
		for _, id := range order {
			a := addBySlot[id]
			rt := rts[id]
			phi := int64(rt.idx) * P / int64(sc.Fleet.Instances) // 均匀相位 phi_i
			outs := buildOutcomes(sc, gid, P, id, rt.idx, a.NewGeneration, a.BornAtMS, a.WarmUntilMS, phi)
			for k := range outs {
				o := outs[k]
				res.Outcomes = append(res.Outcomes, o)
				events = append(events, simEvent{at: o.DoneAtMS, kind: "probe_obs", slot: id, out: &o})
			}
		}

		sort.SliceStable(events, func(i, j int) bool {
			if events[i].at != events[j].at {
				return events[i].at < events[j].at
			}
			return eventKindRank(events[i].kind) < eventKindRank(events[j].kind)
		})

		j1Order, j2Order := 0, 0
		for _, ev := range events {
			rt := rts[ev.slot]
			switch ev.kind {
			case "release_drain":
				d := drainBySlot[ev.slot]
				g.ReleaseDrainEvents++
				g.Events = append(g.Events, AuditEvent{
					AtMS: ev.at, GroupID: gid, Slot: ev.slot, Kind: "release_drain",
					Detail: fmt.Sprintf("%s batch=%d %s", led.ReleaseID, d.Batch, d.OldGeneration),
				})
				rt.member = false
				rt.state = nil
				rt.gen = ""
			case "generation_born":
				a := addBySlot[ev.slot]
				rt.gen = a.NewGeneration
				rt.bornAt = a.BornAtMS
				rt.warmUntil = a.WarmUntilMS
				rt.member = false
				rt.state = health.NewProbeState(pol)
				g.Events = append(g.Events, AuditEvent{
					AtMS: ev.at, GroupID: gid, Slot: ev.slot, Kind: "generation_born",
					Detail: a.NewGeneration,
				})
			case "probe_obs":
				o := ev.out
				if rt.state == nil {
					continue // 旧代已摘除，理论上不会有新代之前的 observation
				}
				var obsErr error
				if o.Fail {
					obsErr = fmt.Errorf("probe failed: %s", o.FailReason)
				}
				tr, changed := rt.state.Observe(time.UnixMilli(o.DoneAtMS), obsErr)
				if !changed {
					continue
				}
				g.Events = append(g.Events, AuditEvent{
					AtMS: tr.At.UnixMilli(), GroupID: gid, Slot: ev.slot, Kind: "state_transition",
					From: string(tr.From), To: string(tr.To), Incident: o.Incident, Detail: tr.Reason,
				})
				if tr.To == health.ProbeReady {
					rt.member = true
					g.ReadyAddEvents++
					g.Events = append(g.Events, AuditEvent{
						AtMS: tr.At.UnixMilli(), GroupID: gid, Slot: ev.slot, Kind: "ready_add",
						Detail: rt.gen,
					})
				}
				if tr.From == health.ProbeReady && tr.To == health.ProbeNotReady && rt.member {
					nr := countNotReady(rts)
					d := guard.Decide(nr)
					admit := d.Admit
					g.Events = append(g.Events, AuditEvent{
						AtMS: tr.At.UnixMilli(), GroupID: gid, Slot: ev.slot,
						Kind:     map[bool]string{true: "guard_admit", false: "guard_hold"}[admit],
						Incident: o.Incident, Admit: &admit,
						UnhealthyRatio: d.UnhealthyRatio, Quota: d.Quota,
						Detail: fmt.Sprintf("not_ready=%d quota=%d admitted_in_burst=%d correlated=%v tripped=%v",
							nr, d.Quota, d.AdmittedInBurst, d.Correlated, d.Tripped),
					})
					detail := SlotIncidentDetail{
						Slot: ev.slot, TransitionAtMS: tr.At.UnixMilli(),
						SecondFailIssueMS: o.IssueAtMS, GuardAdmitted: admit,
						DecisionAtMS: tr.At.UnixMilli(),
					}
					if admit {
						g.Events = append(g.Events, AuditEvent{
							AtMS: tr.At.UnixMilli(), GroupID: gid, Slot: ev.slot, Kind: "probe_removal",
							Incident: o.Incident, Detail: "readiness threshold reached; guard admitted eviction",
						})
					}
					switch o.Incident {
					case "jitter-1":
						if admit {
							g.J1AdmittedMisremoved++
						} else {
							g.J1GuardHeld++
						}
						g.J1CandidateTransitions++
						j1Order++
						detail.Order = j1Order
						g.J1Slots = append(g.J1Slots, detail)
					case "outage-1":
						if admit {
							g.J2AdmittedCorrect++
						} else {
							g.J2GuardHeld++
						}
						g.J2CandidateTransitions++
						j2Order++
						detail.Order = j2Order
						g.J2Slots = append(g.J2Slots, detail)
					}
				}
				// 舰队全部恢复 Ready 后，闸门开始下一个事件簇配额。
				if countNotReady(rts) == 0 {
					guard.Reset()
				}
			}
		}

		n := float64(sc.Fleet.Instances)
		// 两个事件簇的峰值份额分别从闸门决策事件重算（决策时携带候选后份额）。
		g.J1PeakVerdictRatio = round4(peakClusterRatio(g.Events, "jitter-1", sc.Fleet.Instances))
		g.J2PeakVerdictRatio = round4(peakClusterRatio(g.Events, "outage-1", sc.Fleet.Instances))
		g.J1ActualRemovalRatio = round4(float64(g.J1AdmittedMisremoved) / n)
		g.J2ActualRemovalRatio = round4(float64(g.J2AdmittedCorrect) / n)
		g.MisremoveRatio = g.J1ActualRemovalRatio
		g.TimingDeviationPP = round2((g.MisremoveRatio - rho) * 100)
		if rho > 0 {
			g.TimingRelativeDevPct = round2((g.MisremoveRatio - rho) / rho * 100)
		}
		g.MisRatioWithinBand = g.MisremoveRatio >= lo-1e-9 && g.MisremoveRatio <= hi+1e-9

		res.Groups = append(res.Groups, g)
	}
	return res
}

func eventKindRank(k string) int {
	switch k {
	case "release_drain":
		return 0
	case "generation_born":
		return 1
	case "probe_obs":
		return 2
	default:
		return 3
	}
}

func countNotReady(rts map[string]*slotRuntime) int {
	n := 0
	for _, rt := range rts {
		if rt.state != nil && rt.state.State() == health.ProbeNotReady {
			n++
		}
	}
	return n
}

// peakClusterRatio 从闸门事件里取该事件簇观测到的最大 NotReady 份额。
func peakClusterRatio(events []AuditEvent, incident string, n int) float64 {
	peak := 0.0
	for _, e := range events {
		if (e.Kind == "guard_admit" || e.Kind == "guard_hold") && e.Incident == incident {
			if e.UnhealthyRatio > peak {
				peak = e.UnhealthyRatio
			}
		}
	}
	return peak
}

// buildOutcomes 生成一个新代实例在其生命周期内的全部探针结果。
func buildOutcomes(sc *Scenario, gid string, P int64, slot string, idx int, gen string,
	bornAt, warmUntil, phi int64) []ProbeOutcome {
	T := sc.Probe.TimeoutMS
	var outs []ProbeOutcome
	k := int64(0)
	// 找到第一个 issue >= bornAt 的网格序号。
	if phi >= bornAt {
		k = 0
	} else {
		k = (bornAt - phi + P - 1) / P // ceil((born-phi)/P)
	}
	for {
		issue := phi + k*P
		if issue >= sc.Clock.HorizonMS {
			break
		}
		if issue < bornAt { // 理论上不会，防御
			k++
			continue
		}
		o := ProbeOutcome{
			GroupID: gid, PeriodMS: P, Slot: slot, SlotIndex: idx,
			Generation: gen, IssueAtMS: issue,
		}
		switch {
		case issue < warmUntil:
			o.Fail = true
			o.Incident = "warmup"
			o.FailReason = "dependency_initializing"
			o.DoneAtMS = issue + 100
		default:
			inc, overlap := overlappingEvent(sc.DependencyEvents, issue, T)
			if overlap {
				o.Fail = true
				o.Incident = inc.ID
				o.FailReason = "timeout_overlap"
				o.DoneAtMS = issue + T
			} else {
				o.Fail = false
				o.DoneAtMS = issue + 50
			}
		}
		outs = append(outs, o)
		k++
	}
	return outs
}

// overlappingEvent 返回检查窗口 [issue, issue+T) 与之相交的坏区间（半开区间）。
func overlappingEvent(evs []DepEvent, issue, T int64) (DepEvent, bool) {
	checkEnd := issue + T
	for _, e := range evs {
		if issue < e.EndMS && checkEnd > e.StartMS {
			return e, true
		}
	}
	return DepEvent{}, false
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }
func round4(x float64) float64 { return math.Round(x*10000) / 10000 }
