package connlab

import (
	"sort"
	"time"
)

// VClock 是确定性虚拟时钟：只有显式 Sleep 才推进，因此耗时恒等式
// 在仿真里是精确的（不依赖调度抖动）。
type VClock struct{ now time.Duration }

// Now 返回虚拟当前时刻（从 0 起）。
func (c *VClock) Now() time.Duration { return c.now }

// Sleep 让虚拟时间前进 d。
func (c *VClock) Sleep(d time.Duration) { c.now += d }

// SegmentKind 标识时间轴上一段的性质。
type SegmentKind string

const (
	// SegSQL 本地数据库工作（语句/提交），持有连接但不发起远程调用。
	SegSQL SegmentKind = "sql"
	// SegRemote 事务内的远程调用等待。
	SegRemote SegmentKind = "remote"
	// SegHold 连接持有区间（整段事务，用于画连接轨道）。
	SegHold SegmentKind = "hold"
)

// Segment 是时间轴上的一段 [Start, End)。
type Segment struct {
	Kind  SegmentKind   `json:"kind"`
	Name  string        `json:"name"`
	Group string        `json:"group,omitempty"`
	Start time.Duration `json:"start_ns"`
	End   time.Duration `json:"end_ns"`
}

// Duration 返回段长。
func (s Segment) Duration() time.Duration { return s.End - s.Start }

// SegmentMS / StartMS / EndMS 给 JSON/绘图用整数毫秒。
func (s Segment) StartMS() int64 { return int64(s.Start / time.Millisecond) }
func (s Segment) EndMS() int64   { return int64(s.End / time.Millisecond) }
func (s Segment) DurationMS() int64 {
	return int64(s.Duration() / time.Millisecond)
}

// Step 是时间轴计划里的一步：要么是本地 SQL（Cost>0、无 Group），
// 要么是远程调用（绑定 Catalog 里的 Call）。
type Step struct {
	Kind   SegmentKind
	Name   string
	Group  string
	Cost   time.Duration // SQL 耗时；远程步忽略，取 Call.Duration
	Call   *Call
	FailAt int // >=0 表示执行到第几步（从 0 起）后注入失败；-1 全成功
}

// Timeline 是一次事务执行的完整时间账。
type Timeline struct {
	// ConnID 是被占用的池连接编号。
	ConnID int `json:"conn_id"`
	// AcquiredAt / ReleasedAt 是连接从池里借出与归还的虚拟时刻。
	AcquiredAt time.Duration `json:"acquired_ns"`
	ReleasedAt time.Duration `json:"released_ns"`
	// Hold 是连接持有时长 = ReleasedAt - AcquiredAt。
	Hold time.Duration `json:"hold_ns"`
	// LocalTotal 是全部本地 SQL/提交耗时之和。
	LocalTotal time.Duration `json:"local_ns"`
	// RemoteTotal 是全部事务内远程调用耗时之和。
	RemoteTotal time.Duration `json:"remote_ns"`
	// Segments 按时间顺序记录每一段（不含 hold 轨道）。
	Segments []Segment `json:"segments"`
	// HoldSegment 是连接持有轨道。
	HoldSegment Segment `json:"hold_segment"`
	// Committed 表示事务是否走到提交；注入失败时为 false（并已回滚）。
	Committed bool `json:"committed"`
	// FailedStep 是注入失败的步下标，-1 表示无失败。
	FailedStep int `json:"failed_step"`
}

// HoldMS 等给报告/JSON 的毫秒便捷值。
func (t *Timeline) HoldMS() int64   { return int64(t.Hold / time.Millisecond) }
func (t *Timeline) LocalMS() int64  { return int64(t.LocalTotal / time.Millisecond) }
func (t *Timeline) RemoteMS() int64 { return int64(t.RemoteTotal / time.Millisecond) }
func (t *Timeline) RemoteSharePct() float64 {
	if t.Hold == 0 {
		return 0
	}
	return float64(t.RemoteTotal) / float64(t.Hold) * 100
}

// Identity 校验核心恒等式：
//
//	连接持有时间 T_hold = T_local(SQL+commit) + Σ_i T_remote_i
//
// 这是"事务持连接时间等于其内所有远程调用耗时之和"的精确一般形式；
// 当本地耗时记账为 0（或把本地段单独扣除后只看远程占用）时，
// T_hold 严格等于 Σ T_remote_i。
func (t *Timeline) Identity() bool {
	return t.Hold == t.LocalTotal+t.RemoteTotal &&
		t.Hold == t.ReleasedAt-t.AcquiredAt
}

// RunTimeline 在虚拟时钟上执行计划，逐段记账。失败注入只影响 Committed，
// 不改变已发生段的时间账（失败前的远程等待照样占着连接）。
func RunTimeline(connID int, steps []Step, failAt int) *Timeline {
	clk := &VClock{}
	tl := &Timeline{ConnID: connID, FailedStep: -1}
	tl.AcquiredAt = clk.Now()
	tl.HoldSegment = Segment{Kind: SegHold, Name: "db-conn#1 持有", Start: tl.AcquiredAt}

	for i, st := range steps {
		if failAt == i {
			// 故障在该步开始前注入：连接仍被持有到回滚/释放时刻，
			// 这里让回滚本身消耗 0 虚拟时间（真实回滚是本地操作，
			// 已包含在 LocalTotal 的口径里，测试另行覆盖）。
			tl.FailedStep = i
			break
		}
		start := clk.Now()
		var dur time.Duration
		switch st.Kind {
		case SegRemote:
			if st.Call != nil {
				dur = st.Call.Duration
			} else {
				dur = st.Cost
			}
			clk.Sleep(dur)
			tl.RemoteTotal += dur
			tl.Segments = append(tl.Segments, Segment{
				Kind: SegRemote, Name: st.Name, Group: st.Group,
				Start: start, End: clk.Now(),
			})
		default: // SegSQL
			dur = st.Cost
			clk.Sleep(dur)
			tl.LocalTotal += dur
			tl.Segments = append(tl.Segments, Segment{
				Kind: SegSQL, Name: st.Name,
				Start: start, End: clk.Now(),
			})
		}
	}

	tl.ReleasedAt = clk.Now()
	tl.Hold = tl.ReleasedAt - tl.AcquiredAt
	tl.HoldSegment.End = tl.ReleasedAt
	tl.Committed = tl.FailedStep == -1
	return tl
}

// CanonicalSteps 构造题目场景的标准事务计划：
// 本地写 → G1(50) → 本地写 → G2(800) → G3(200) → G4(350) → 本地幂等标记。
// 本地三段合计 12ms。
func CanonicalSteps(calls []Call) []Step {
	idx := ByGroup(calls)
	g := func(group string) *Call { c := idx[group]; return &c }
	return []Step{
		{Kind: SegSQL, Name: "orders.insert", Cost: 5 * time.Millisecond},
		{Kind: SegRemote, Name: idx["G1"].Name, Group: "G1", Call: g("G1")},
		{Kind: SegSQL, Name: "order_items.batchInsert", Cost: 4 * time.Millisecond},
		{Kind: SegRemote, Name: idx["G2"].Name, Group: "G2", Call: g("G2")},
		{Kind: SegRemote, Name: idx["G3"].Name, Group: "G3", Call: g("G3")},
		{Kind: SegRemote, Name: idx["G4"].Name, Group: "G4", Call: g("G4")},
		{Kind: SegSQL, Name: "idem.mark", Cost: 3 * time.Millisecond},
	}
}

// MovedOutSteps 构造"把 M 集合移出事务"后的两段式计划时间账：
// 先在不持有连接的情况下顺序执行 M 内远程调用（返回的 Timeline 里
// 连接轨道为空——由 RunMovedTimeline 分别记账），再开短事务执行
// 本地三段与不在 M 内的远程调用（G3/G4）。
//
// 返回的 connTimeline 只统计连接持有段；preRemote 是移出部分的时间账。
func RunMovedTimeline(calls []Call) (preRemote []Segment, connTL *Timeline) {
	move := MoveSet(calls)
	preClk := &VClock{}
	for _, c := range move {
		start := preClk.Now()
		preClk.Sleep(c.Duration)
		preRemote = append(preRemote, Segment{
			Kind: SegRemote, Name: c.Name, Group: c.Group,
			Start: start, End: preClk.Now(),
		})
	}

	stay := make([]Step, 0, len(calls)-len(move)+3)
	stay = append(stay,
		Step{Kind: SegSQL, Name: "orders.insert", Cost: 5 * time.Millisecond},
		Step{Kind: SegSQL, Name: "order_items.batchInsert", Cost: 4 * time.Millisecond},
	)
	for _, c := range calls {
		if InMoveSet(c) {
			continue
		}
		cc := c
		stay = append(stay, Step{
			Kind: SegRemote, Name: c.Name, Group: c.Group, Call: &cc,
		})
	}
	stay = append(stay, Step{Kind: SegSQL, Name: "idem.mark", Cost: 3 * time.Millisecond})
	connTL = RunTimeline(1, stay, -1)
	return preRemote, connTL
}

// SortedSegments 便于稳定输出。
func SortedSegments(segs []Segment) []Segment {
	out := append([]Segment(nil), segs...)
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}
