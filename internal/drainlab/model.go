// Package drainlab 用确定性整数毫秒虚拟时钟复现「停机顺序 × 长轮询时长 × 排空上限」
// 的四组核对实验，并把网关记录、解析核对与声明式检查写成可复算产物。
//
// 时间口径：所有时刻都是相对「宣布停机 T0 = 故事时钟 9.050s」的整数毫秒偏移；
// 故事时钟以毫秒记（9000 = 第九秒整，9003 = 第九秒零三，9050 = 第九秒零五，
// 9060 = 第九秒零六）。整数毫秒避免浮点边界歧义，边界约定在 sim.go 中显式实现。
package drainlab

// Outcome 是一条请求在某次停机回放中的终态。
type Outcome string

const (
	// OutcomeServed 在拆连截止前收到完整回包。
	OutcomeServed Outcome = "served"
	// OutcomeCut 已被监听接受、但自然完成时刻晚于拆连截止，连接被强切（漏接）。
	OutcomeCut Outcome = "cut"
	// OutcomeRefused 反序流程里监听窗口结束后才到达，拨号/接受被拒（未建立连接）。
	OutcomeRefused Outcome = "refused"
	// OutcomeRefusedFast 正序流程在 T0 关监听后到达，被快速拒绝（可由网关重试）。
	OutcomeRefusedFast Outcome = "refused_fast"
)

// Kind 区分普通短请求与长轮询连接。
type Kind string

const (
	KindOrdinary Kind = "ordinary"
	KindLong     Kind = "long"
)

// T0StoryMS 是宣布停机在故事时钟上的毫秒数：第九秒零五 = 9.050s。
const T0StoryMS int64 = 9050

// Row 是网关台账里的一条请求记录（到达时间与类型）。
type Row struct {
	ID       string `json:"id"`
	StoryMS  int64  `json:"story_ms"`  // 故事时钟到达毫秒
	OffsetMS int64  `json:"offset_ms"` // 相对 T0 的偏移毫秒 = StoryMS - 9050
	Kind     Kind   `json:"kind"`
	HoldMS   int64  `json:"hold_ms"` // 普通请求的处理耗时；长轮询取 Group.PollMS
	Note     string `json:"note,omitempty"`
}

// Group 是四组实验之一：轮询时长 P × 排空上限 D。
type Group struct {
	ID     string `json:"id"`
	PollMS int64  `json:"poll_ms"` // P：该组长轮询的挂起时长（题面示例 30s / 600s）
	CapMS  int64  `json:"cap_ms"`  // D：排空上限（题面示例 5s / 30s）
}

// Scenario 是固定的请求台账与四组网格。
type Scenario struct {
	Name   string  `json:"name"`
	T0MS   int64   `json:"t0_story_ms"`
	Rows   []Row   `json:"rows"`
	Groups []Group `json:"groups"`
}

// DefaultScenario 返回题面参数对应的确定性场景。
//
// 台账刻意把题面锚点逐条落表：
//   - REQ-001：第九秒发出、第九秒零三回包（3ms 普通请求，进旧在途计数且在 T0 前结束）；
//   - LP-04  ：故事时钟 9.060（T0+10ms）到达，即「第九秒零六仍有新请求被接入」的那条；
//   - LP-01/02/03：宣布前 100ms、1ms 与宣布瞬间已存在的长连接，用于反解排空上限；
//   - LP-06..LP-09：T0 后 50ms/500ms/3s/30s 到达，覆盖两个排空上限的边界。
//
// 到达节奏是本实验声明的确定性负载（题面只给锚点时刻与两档参数，未给完整流量），
// 所有计数都由 cmd/drainlab 用这份台账逐行算出，可用 go test 复算。
func DefaultScenario() Scenario {
	rows := []Row{
		{ID: "REQ-001", StoryMS: 9000, OffsetMS: -50, Kind: KindOrdinary, HoldMS: 3,
			Note: "第九秒发出，第九秒零三收到回包（3ms 普通请求，旧在途计数可见）"},
		{ID: "LP-01", StoryMS: 8950, OffsetMS: -100, Kind: KindLong,
			Note: "宣布前 100ms 已建立的长轮询"},
		{ID: "LP-02", StoryMS: 9049, OffsetMS: -1, Kind: KindLong,
			Note: "宣布前 1ms 已建立的长轮询（最贴近 T0 的在册长连接）"},
		{ID: "LP-03", StoryMS: 9050, OffsetMS: 0, Kind: KindLong,
			Note: "宣布瞬间到达的长轮询（边界行）"},
		{ID: "LP-04", StoryMS: 9060, OffsetMS: 10, Kind: KindLong,
			Note: "第九秒零六仍被接入：宣布后 +10ms 的新长连接（题面锚点）"},
		{ID: "LP-05", StoryMS: 9061, OffsetMS: 11, Kind: KindLong,
			Note: "宣布后 +11ms 到达"},
		{ID: "LP-06", StoryMS: 9100, OffsetMS: 50, Kind: KindLong,
			Note: "宣布后 +50ms 到达"},
		{ID: "LP-07", StoryMS: 9550, OffsetMS: 500, Kind: KindLong,
			Note: "宣布后 +0.5s 到达"},
		{ID: "LP-08", StoryMS: 12050, OffsetMS: 3000, Kind: KindLong,
			Note: "宣布后 +3s 到达（落在 D=5s 窗口内）"},
		{ID: "LP-09", StoryMS: 39050, OffsetMS: 30000, Kind: KindLong,
			Note: "宣布后 +30s 到达（与 D=30s 截止同时刻的边界行）"},
	}
	groups := []Group{
		{ID: "G1", PollMS: 30_000, CapMS: 5_000},
		{ID: "G2", PollMS: 30_000, CapMS: 30_000},
		{ID: "G3", PollMS: 600_000, CapMS: 5_000},
		{ID: "G4", PollMS: 600_000, CapMS: 30_000},
	}
	return Scenario{Name: "gosvc 停机长轮询四组核对（P∈{30s,600s} × D∈{5s,30s}）", T0MS: T0StoryMS, Rows: rows, Groups: groups}
}

// Fleet 是「最长轮询 vs 平均轮询」反解上限用的混合时长舰队（毫秒）。
// 两组舰队都由题面的两档示例时长 30s/600s 组成。
type Fleet struct {
	ID        string  `json:"id"`
	Durations []int64 `json:"durations_ms"`
	Note      string  `json:"note"`
}

// DefaultFleets 返回两组混合舰队：
//   - F-A：9 条 30s + 1 条 600s，平均 87s；按平均定上限会漏掉那 1 条 600s；
//   - F-B：8 条 30s + 2 条 600s，平均 144s；按平均定上限会漏掉 2 条 600s（偏差超过一条）。
func DefaultFleets() []Fleet {
	return []Fleet{
		{
			ID:        "F-A-9x30+1x600",
			Durations: append(repeat(30_000, 9), 600_000),
			Note:      "9 条 30s 与 1 条 600s 的混合舰队",
		},
		{
			ID:        "F-B-8x30+2x600",
			Durations: append(repeat(30_000, 8), 600_000, 600_000),
			Note:      "8 条 30s 与 2 条 600s 的混合舰队",
		},
	}
}

func repeat(v int64, n int) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// AvgMS 返回算术平均（整数毫秒截断仅用于展示，判定用浮点比较在 FleetResult 中）。
func AvgMS(xs []int64) float64 {
	var sum int64
	for _, x := range xs {
		sum += x
	}
	return float64(sum) / float64(len(xs))
}

// MaxMS 返回最大值。
func MaxMS(xs []int64) int64 {
	m := xs[0]
	for _, x := range xs[1:] {
		if x > m {
			m = x
		}
	}
	return m
}
