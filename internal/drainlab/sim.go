package drainlab

// Record 是一条请求在某种停机策略回放中的网关/服务端联合记录。
type Record struct {
	GroupID       string  `json:"group_id"`
	Policy        string  `json:"policy"` // buggy-drain-first | correct-close-first | correct-derived-bound
	ID            string  `json:"id"`
	Kind          Kind    `json:"kind"`
	StoryMS       int64   `json:"story_ms"`
	ArriveRelMS   int64   `json:"arrive_rel_ms"`
	HoldMS        int64   `json:"hold_ms"`         // 该请求实际挂起时长（长轮询=组 P）
	CompleteRelMS int64   `json:"complete_rel_ms"` // 自然完成时刻（相对 T0）
	DeadlineRelMS int64   `json:"deadline_rel_ms"` // 本次回放的拆连/排空截止（相对 T0）
	Outcome       Outcome `json:"outcome"`
	CutReason     string  `json:"cut_reason,omitempty"`
	Note          string  `json:"note,omitempty"`
}

// 边界约定（离散事件排序，必须与 analytic.go 的区间谓词保持同一口径）：
//
//	同一虚拟时刻上的事件顺序为：① 该时刻到期的回包完成（e <= C 视为 served）；
//	② 到达事件；③ 截止时刻 C 的关监听/强拆动作。
//	因此 a == C 的到达按「旧监听在关断动作前仍接受」处理（对反序策略是最宽松、
//	也最能暴露顺序缺陷的方向）；正序策略在 T0=0 先执行关监听，故 a >= 0 的
//	到达一律 RefusedFast（a==0 的宣布瞬间行也不例外）。
const (
	PolicyBuggy        = "buggy-drain-first"
	PolicyCorrectCap   = "correct-close-first-same-cap"
	PolicyCorrectBound = "correct-close-first-derived-bound"
)

func holdFor(r Row, g Group) int64 {
	if r.Kind == KindLong {
		return g.PollMS
	}
	return r.HoldMS
}

// ReplayBuggy 复现事故反序：宣布后监听在整个排空上限 D 窗口内保持开放，
// 窗口截止 C=D 时才关监听并强拆所有仍活着的连接。
func ReplayBuggy(sc Scenario, g Group) []Record {
	records := make([]Record, 0, len(sc.Rows))
	for _, r := range sc.Rows {
		hold := holdFor(r, g)
		e := r.OffsetMS + hold
		rec := Record{
			GroupID: g.ID, Policy: PolicyBuggy, ID: r.ID, Kind: r.Kind,
			StoryMS: r.StoryMS, ArriveRelMS: r.OffsetMS, HoldMS: hold,
			CompleteRelMS: e, DeadlineRelMS: g.CapMS, Note: r.Note,
		}
		switch {
		case r.Kind == KindOrdinary:
			// 普通请求走旧在途计数，且台账中唯一的普通请求在 T0 前已完成。
			rec.Outcome = OutcomeServed
		case r.OffsetMS > g.CapMS:
			// 截止后才到达：监听已关，连接根本没建立。
			rec.Outcome = OutcomeRefused
		case e <= g.CapMS:
			// 自然回包时刻不晚于拆连截止（含同一时刻先交付）。
			rec.Outcome = OutcomeServed
		default:
			rec.Outcome = OutcomeCut
			rec.CutReason = "accepted_after_announce_or_open_at_deadline: a+P>D"
		}
		records = append(records, rec)
	}
	return records
}

// ReplayCorrect 复现正确顺序：T0 立即关监听（a>=0 的到达快速拒绝），
// 在册的战前连接用上限 capMS 排空；capMS 可由反解公式取 P_max(+slack)。
func ReplayCorrect(sc Scenario, g Group, capMS int64, policy string) []Record {
	records := make([]Record, 0, len(sc.Rows))
	for _, r := range sc.Rows {
		hold := holdFor(r, g)
		e := r.OffsetMS + hold
		rec := Record{
			GroupID: g.ID, Policy: policy, ID: r.ID, Kind: r.Kind,
			StoryMS: r.StoryMS, ArriveRelMS: r.OffsetMS, HoldMS: hold,
			CompleteRelMS: e, DeadlineRelMS: capMS, Note: r.Note,
		}
		switch {
		case r.Kind == KindOrdinary:
			rec.Outcome = OutcomeServed
		case r.OffsetMS >= 0:
			// 关监听动作在 T0 先于一切同刻/之后的到达。
			rec.Outcome = OutcomeRefusedFast
		case e <= capMS:
			rec.Outcome = OutcomeServed
		default:
			rec.Outcome = OutcomeCut
			rec.CutReason = "listener_closed_first_but_drain_cap_shorter_than_remaining_poll"
		}
		records = append(records, rec)
	}
	return records
}

// ReplayCorrectWithDerivedBound 用反解上限 D*=P+slackMS 跑正序。
func ReplayCorrectWithDerivedBound(sc Scenario, g Group, slackMS int64) []Record {
	bound := g.PollMS + slackMS
	bg := g
	bg.CapMS = bound
	return ReplayCorrect(sc, bg, bound, PolicyCorrectBound)
}

// CountOutcomes 统计一组记录中各终态的条数。
func CountOutcomes(records []Record) map[Outcome]int {
	m := map[Outcome]int{}
	for _, r := range records {
		m[r.Outcome]++
	}
	return m
}

// CutIDs 返回漏接（cut）请求 ID 的有序列表（保持台账顺序）。
func CutIDs(records []Record) []string {
	var ids []string
	for _, r := range records {
		if r.Outcome == OutcomeCut {
			ids = append(ids, r.ID)
		}
	}
	return ids
}
