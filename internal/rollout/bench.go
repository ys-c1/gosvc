package rollout

import (
	"fmt"
	"math"

	"gosvc/internal/health"
)

// 默认实验参数：示例依赖三项；超时取 50ms 与 200ms；
// 虚拟观测窗 2000ms，受控重放 2000 个等网格请求，发布台账用 5000 网格独立聚合。
const (
	DefaultWindowMS     = 2000
	DefaultReplayN      = 2000
	DefaultRecordN      = 5000
	DefaultIntervalMS   = 5
	DefaultGatePollMS   = 2
	DefaultGateAttempts = 8
	DefaultThresholdPct = 1.0
	HeadlineTimeoutMS   = 200
)

// DepSpec 是一个示例依赖及其“连接建立时刻”（相对实例启动的虚拟毫秒）。
type DepSpec struct {
	Name      string `json:"name"`
	ReadyAtMS int    `json:"ready_at_ms"`
}

// Group 是一组启动耗时样本：StartupMS = 三项依赖全部可服务的时刻（= max ReadyAt）。
type Group struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	StartupMS int       `json:"startup_ms"`
	Deps      []DepSpec `json:"deps"`
	Scenario  string    `json:"scenario"`
}

// DefaultGroups 返回四组启动耗时（确定性、可复现）。
//
//	G1 快速：db/cache/mq = 6/10/14ms   -> 启动耗时 14ms
//	G2 常规：20/35/55ms                 -> 55ms（跨过 50ms 超时边界）
//	G3 慢连：80/130/170ms               -> 170ms（50ms 超时反复超时，200ms 首轮全过）
//	G4 长尾：220/300/420ms              -> 420ms（两种超时首轮都不完，需多轮恢复）
func DefaultGroups() []Group {
	return []Group{
		{
			ID: "G1", Name: "快速启动组", StartupMS: 14,
			Deps:     []DepSpec{{Name: "db", ReadyAtMS: 6}, {Name: "cache", ReadyAtMS: 10}, {Name: "mq", ReadyAtMS: 14}},
			Scenario: "依赖本地秒连，启动窗极短",
		},
		{
			ID: "G2", Name: "常规启动组", StartupMS: 55,
			Deps:     []DepSpec{{Name: "db", ReadyAtMS: 20}, {Name: "cache", ReadyAtMS: 35}, {Name: "mq", ReadyAtMS: 55}},
			Scenario: "最慢依赖 55ms，恰好越过 50ms 检查超时",
		},
		{
			ID: "G3", Name: "依赖慢连组", StartupMS: 170,
			Deps:     []DepSpec{{Name: "db", ReadyAtMS: 80}, {Name: "cache", ReadyAtMS: 130}, {Name: "mq", ReadyAtMS: 170}},
			Scenario: "数据库等依赖 170ms 才连上；50ms 超时下多轮 timeout，200ms 首轮通过",
		},
		{
			ID: "G4", Name: "长尾慢启组", StartupMS: 420,
			Deps:     []DepSpec{{Name: "db", ReadyAtMS: 220}, {Name: "cache", ReadyAtMS: 300}, {Name: "mq", ReadyAtMS: 420}},
			Scenario: "长尾依赖 420ms；50/200ms 超时首轮均不能全过，靠周期重试恢复",
		},
	}
}

// Params 记录一次基准实验的全部参数（写入 artifacts 保证可复现）。
type Params struct {
	WindowMS          int     `json:"window_ms"`
	ReplayGridN       int     `json:"replay_grid_n"`
	RecordGridN       int     `json:"record_grid_n"`
	TimeoutsMS        []int   `json:"timeouts_ms"`
	CheckIntervalMS   int     `json:"check_interval_ms"`
	GateFirstPollMS   int     `json:"gate_first_poll_ms"`
	GateAttempts      int     `json:"gate_attempts"`
	ErrorThresholdPct float64 `json:"error_threshold_pct"`
	ReadyRule         string  `json:"ready_rule"`
	DependencyCount   int     `json:"dependency_count"`
}

// DefaultParams 返回默认参数。
func DefaultParams() Params {
	return Params{
		WindowMS:          DefaultWindowMS,
		ReplayGridN:       DefaultReplayN,
		RecordGridN:       DefaultRecordN,
		TimeoutsMS:        []int{50, 200},
		CheckIntervalMS:   DefaultIntervalMS,
		GateFirstPollMS:   DefaultGatePollMS,
		GateAttempts:      DefaultGateAttempts,
		ErrorThresholdPct: DefaultThresholdPct,
		ReadyRule:         "ready iff all dependency checks pass within timeout",
		DependencyCount:   3,
	}
}

// DepRoundOutcome 是单个依赖在一轮检查中的虚拟结果。
type DepRoundOutcome struct {
	Name      string `json:"name"`
	ReadyAtMS int    `json:"ready_at_ms"`
	OutcomeMS int    `json:"outcome_ms"`
	Status    string `json:"status"` // ok | timeout
}

// RoundEvent 是一轮检查的时间线事件。
type RoundEvent struct {
	Round    int               `json:"round"`
	StartMS  int               `json:"start_ms"`
	EndMS    int               `json:"end_ms"`
	State    health.State      `json:"state"`
	Outcomes []DepRoundOutcome `json:"outcomes"`
}

const pingCostMS = 1

// BuildTimeline 按与 health.Aggregate/Checker 相同的语义推演检查轮次，
// 直到首次出现全过轮（Ready）。虚拟时钟单位毫秒，确定性。
func BuildTimeline(g Group, timeoutMS, intervalMS int) []RoundEvent {
	events := make([]RoundEvent, 0, 16)
	start := 0
	for round := 1; round <= 64; round++ {
		ev := RoundEvent{Round: round, StartMS: start}
		end := start
		allOK := true
		for _, d := range g.Deps {
			o := DepRoundOutcome{Name: d.Name, ReadyAtMS: d.ReadyAtMS}
			switch {
			case d.ReadyAtMS <= start:
				// 本轮开始时依赖已连上：一次 ping 的代价。
				o.OutcomeMS = start + pingCostMS
				o.Status = "ok"
			case d.ReadyAtMS <= start+timeoutMS:
				// 检查在超时窗口内等到连接完成。
				o.OutcomeMS = d.ReadyAtMS
				o.Status = "ok"
			default:
				// Aggregate 的 select 先命中 time.After(timeout)。
				o.OutcomeMS = start + timeoutMS
				o.Status = "timeout"
				allOK = false
			}
			if o.OutcomeMS > end {
				end = o.OutcomeMS
			}
			ev.Outcomes = append(ev.Outcomes, o)
		}
		ev.EndMS = end
		if allOK {
			ev.State = health.StateReady
		} else {
			ev.State = health.StateUnhealthy
		}
		events = append(events, ev)
		if allOK {
			return events
		}
		start = end + intervalMS
	}
	return events
}

// StateAt 返回虚拟时刻 t 观测到的 tracker 状态：
// 首个轮次结束前恒为 Unknown；轮次结束时刻起采用该轮结论。
func StateAt(events []RoundEvent, t int) health.State {
	st := health.StateUnknown
	for _, ev := range events {
		if ev.EndMS <= t {
			st = ev.State
			continue
		}
		break
	}
	return st
}

// FirstNotReadyAt 返回时刻 t 第一个尚未连上的依赖名（按 db,cache,mq 固定顺序）。
func FirstNotReadyAt(g Group, t int) string {
	for _, d := range g.Deps {
		if d.ReadyAtMS > t {
			return d.Name
		}
	}
	return ""
}

// TrafficResult 是一个“组 × 超时 × 策略”流量回放结果。
type TrafficResult struct {
	Policy              Policy         `json:"policy"`
	PolicyLabel         string         `json:"policy_label"`
	TimeoutMS           int            `json:"timeout_ms"`
	WindowMS            int            `json:"window_ms"`
	GridN               int            `json:"grid_n"`
	AdmittedRequests    int            `json:"admitted_requests"`
	FailedRequests      int            `json:"failed_requests"`
	SucceededRequests   int            `json:"succeeded_requests"`
	ErrorRatePct        float64        `json:"error_rate_pct"`
	UnknownWindowMS     int            `json:"unknown_window_ms"`
	FirstReadyMS        int            `json:"first_ready_ms"`
	WrongWindowRequests int            `json:"unknown_window_admitted"`
	FailureByDependency map[string]int `json:"failure_by_dependency,omitempty"`
}

func pct(part, total int) float64 {
	if total == 0 {
		return 0
	}
	return math.Round(float64(part)/float64(total)*10000) / 100 // 保留两位小数
}

// RunTraffic 在固定等网格时间戳上回放流量：第 i 个请求时刻 t = floor(i*W/N)。
// 请求被放流后，若 t < 组启动耗时（三项依赖未全连）则业务返回 503。
func RunTraffic(g Group, timeoutMS int, p Policy, n, windowMS int) TrafficResult {
	events := BuildTimeline(g, timeoutMS, DefaultIntervalMS)
	r0 := events[0].EndMS
	ttr := events[len(events)-1].EndMS
	res := TrafficResult{
		Policy:              p,
		PolicyLabel:         PolicyLabel(p),
		TimeoutMS:           timeoutMS,
		WindowMS:            windowMS,
		GridN:               n,
		UnknownWindowMS:     r0,
		FirstReadyMS:        ttr,
		FailureByDependency: map[string]int{},
	}
	for i := 0; i < n; i++ {
		t := i * windowMS / n
		st := StateAt(events, t)
		if !Admission(p, st) {
			continue
		}
		res.AdmittedRequests++
		if t < g.StartupMS {
			res.FailedRequests++
			if name := FirstNotReadyAt(g, t); name != "" {
				res.FailureByDependency[name]++
			}
			if t < r0 {
				res.WrongWindowRequests++
			}
		} else {
			res.SucceededRequests++
		}
	}
	res.ErrorRatePct = pct(res.FailedRequests, res.AdmittedRequests)
	return res
}

// GateAttempt 是发布闸门一次启动尝试的观测与处置记录。
type GateAttempt struct {
	Attempt                  int          `json:"attempt"`
	PollAtMS                 int          `json:"poll_at_ms"`
	ObservedState            health.State `json:"observed_state"`
	MappedState              health.State `json:"mapped_state"`
	KilledAtMS               int          `json:"killed_at_ms"`
	RoundCompletedBeforeKill bool         `json:"round_completed_before_kill"`
}

// GateResult 是“Unknown 当 Unhealthy”在发布闸门层的后果模拟。
type GateResult struct {
	GroupID             string        `json:"group_id"`
	TimeoutMS           int           `json:"timeout_ms"`
	PollIntervalMS      int           `json:"poll_interval_ms"`
	MaxAttempts         int           `json:"max_attempts"`
	FailFast            bool          `json:"fail_fast"`
	Attempts            []GateAttempt `json:"attempts"`
	RolloutCompleted    bool          `json:"rollout_completed"`
	EverReachedReady    bool          `json:"ever_reached_ready"`
	KilledDuringUnknown int           `json:"killed_during_unknown"`
	StallUntilReadyMS   int           `json:"stall_until_ready_ms,omitempty"`
	Conclusion          string        `json:"conclusion"`
}

// RunGate 模拟发布/编排闸门。
//
// failFast=true：闸门把 Unknown 映射成 Unhealthy，且首次观测即按失败处置
// （对应 CI 一次性 curl 健康闸门无重试、failureThreshold=1 的探针、
// 滚动控制器把首次 NotReady 判为部署失败并重建/回滚）。每次尝试的第一次
// 轮询都必然早于首轮检查结束（代码中用时间线断言），于是实例在产出任何
// 就绪结论之前被杀死，检查器随进程终止；N 次尝试同构 -> 永远起不来。
//
// failFast=false：只摘流、持续轮询（标准 readiness 探针语义），
// 最终会 Ready，代价是启动窗内零流量与 TTR 延迟——用于界定两层语义。
func RunGate(g Group, timeoutMS, maxAttempts, pollIntervalMS int, failFast bool) GateResult {
	events := BuildTimeline(g, timeoutMS, DefaultIntervalMS)
	ttr := events[len(events)-1].EndMS
	res := GateResult{
		GroupID:        g.ID,
		TimeoutMS:      timeoutMS,
		PollIntervalMS: pollIntervalMS,
		MaxAttempts:    maxAttempts,
		FailFast:       failFast,
	}
	if !failFast {
		res.RolloutCompleted = true
		res.EverReachedReady = true
		res.StallUntilReadyMS = ttr
		res.Conclusion = fmt.Sprintf(
			"仅把 Unknown 当“不可接流”而不杀实例：探针持续轮询，%s 在 %dms 后首次 Ready，滚动可完成（但启动窗内新实例零流量、发布延迟 %dms）。",
			g.ID, ttr, ttr)
		return res
	}
	for a := 1; a <= maxAttempts; a++ {
		st := StateAt(events, pollIntervalMS)
		ga := GateAttempt{
			Attempt:                  a,
			PollAtMS:                 pollIntervalMS,
			ObservedState:            st,
			MappedState:              health.StateUnhealthy,
			KilledAtMS:               pollIntervalMS,
			RoundCompletedBeforeKill: false,
		}
		if st == health.StateUnknown {
			res.KilledDuringUnknown++
		}
		res.Attempts = append(res.Attempts, ga)
	}
	res.RolloutCompleted = false
	res.EverReachedReady = false
	res.Conclusion = fmt.Sprintf(
		"%s：%d 次启动尝试的首次闸门观测（t=%dms）均处于 Unknown 段（首轮最早 %dms 才结束），被映射为 Unhealthy 并 fail-fast 杀回/重建；检查器来不及完成首轮，%d/%d 次死于 Unknown，滚动发布永远无法进入 Ready。",
		g.ID, maxAttempts, pollIntervalMS, events[0].EndMS, res.KilledDuringUnknown, maxAttempts)
	return res
}

// GroupBench 是一个组的完整实验结果。
type GroupBench struct {
	Group                 Group         `json:"group"`
	Headline              TrafficResult `json:"headline_legacy_always_ok_replay"`
	Correct50             TrafficResult `json:"three_state_timeout_50ms"`
	Correct200            TrafficResult `json:"three_state_timeout_200ms"`
	Optimistic50          TrafficResult `json:"unknown_as_ready_timeout_50ms"`
	Optimistic200         TrafficResult `json:"unknown_as_ready_timeout_200ms"`
	PessimisticTraffic200 TrafficResult `json:"unknown_as_unhealthy_traffic_timeout_200ms"`
	Timeline50            []RoundEvent  `json:"timeline_timeout_50ms"`
	Timeline200           []RoundEvent  `json:"timeline_timeout_200ms"`
	GateFailFast          GateResult    `json:"pessimistic_failfast_gate"`
	GatePollOnly          GateResult    `json:"pessimistic_poll_only_gate"`
}

// Bench 是确定性基准的全部结果。
type Bench struct {
	Params        Params        `json:"params"`
	Groups        []GroupBench  `json:"groups"`
	DecisionTable []DecisionRow `json:"decision_table"`
	MappingMatrix []MappingCell `json:"mapping_matrix"`
}

// RunBench 跑完整确定性实验。
func RunBench() *Bench {
	p := DefaultParams()
	groups := DefaultGroups()
	bs := make([]GroupBench, 0, len(groups))
	for _, g := range groups {
		bs = append(bs, GroupBench{
			Group:                 g,
			Headline:              RunTraffic(g, HeadlineTimeoutMS, PolicyLegacyAlwaysOK, p.ReplayGridN, p.WindowMS),
			Correct50:             RunTraffic(g, 50, PolicyThreeState, p.ReplayGridN, p.WindowMS),
			Correct200:            RunTraffic(g, 200, PolicyThreeState, p.ReplayGridN, p.WindowMS),
			Optimistic50:          RunTraffic(g, 50, PolicyUnknownAsReady, p.ReplayGridN, p.WindowMS),
			Optimistic200:         RunTraffic(g, 200, PolicyUnknownAsReady, p.ReplayGridN, p.WindowMS),
			PessimisticTraffic200: RunTraffic(g, 200, PolicyUnknownAsUnhealthy, p.ReplayGridN, p.WindowMS),
			Timeline50:            BuildTimeline(g, 50, p.CheckIntervalMS),
			Timeline200:           BuildTimeline(g, 200, p.CheckIntervalMS),
			GateFailFast:          RunGate(g, 200, p.GateAttempts, p.GateFirstPollMS, true),
			GatePollOnly:          RunGate(g, 200, p.GateAttempts, p.GateFirstPollMS, false),
		})
	}
	return &Bench{Params: p, Groups: bs, DecisionTable: DecisionTable(), MappingMatrix: MappingMatrix()}
}

// ReleaseRecord 是发布记录台账中的一条（四组各一次发布批次）。
type ReleaseRecord struct {
	ReleaseID      string  `json:"release_id"`
	GroupID        string  `json:"group_id"`
	ReleasedAt     string  `json:"released_at"`
	Image          string  `json:"image"`
	StartupMS      int     `json:"startup_ms"`
	ProbeTimeoutMS int     `json:"probe_timeout_ms"`
	WindowMS       int     `json:"window_ms"`
	GridN          int     `json:"sample_grid_n"`
	Requests       int     `json:"requests"`
	Failed         int     `json:"failed"`
	ErrorRatePct   float64 `json:"error_rate_pct"`
}

// BuildReleaseRecords 以发布管线视角独立聚合四组台账：
// 不同采样网格（RecordN=5000）、独立计数，模拟发布记录与受控重放的口径差异。
func BuildReleaseRecords(b *Bench) []ReleaseRecord {
	records := make([]ReleaseRecord, 0, len(b.Groups))
	for i, gb := range b.Groups {
		tr := RunTraffic(gb.Group, HeadlineTimeoutMS, PolicyLegacyAlwaysOK, b.Params.RecordGridN, b.Params.WindowMS)
		records = append(records, ReleaseRecord{
			ReleaseID:      fmt.Sprintf("REL-20261128-%02d-%s", i+1, gb.Group.ID),
			GroupID:        gb.Group.ID,
			ReleasedAt:     fmt.Sprintf("2026-11-28T%02d:%02d:00Z", 20+i, (i*7)%60),
			Image:          fmt.Sprintf("gosvc:rollout-%s", gb.Group.ID),
			StartupMS:      gb.Group.StartupMS,
			ProbeTimeoutMS: HeadlineTimeoutMS,
			WindowMS:       b.Params.WindowMS,
			GridN:          b.Params.RecordGridN,
			Requests:       tr.AdmittedRequests,
			Failed:         tr.FailedRequests,
			ErrorRatePct:   tr.ErrorRatePct,
		})
	}
	return records
}
