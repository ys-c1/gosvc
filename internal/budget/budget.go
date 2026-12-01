// Package budget 实现串联中间件链的共享时间预算（截止时间）传播。
//
// 问题背景：mock 说明要求每个接口的耗时有上限 B（题设 B=800ms）。
// 若把每一层的超时 T_i 各自独立配置，再把"总预算"写成各层超时之和
//
//	B_naive = Σ_i T_i
//
// 那么每一层独立计时只保证 d_i ≤ T_i，串行链的端到端耗时却是
//
//	L = Σ_i d_i + ε
//
// 最坏情况下 L = Σ_i T_i，可以是 B 的 n 倍（n=3、T_i=800ms 时为 2400ms）。
// 可见"每层独立计时"不等于"总时间受控"。
//
// 正确做法是为整条请求建立一个共享截止时间 D = t0 + B：后一层的超时
// 必须从前一层执行后剩余的预算推出
//
//	G_i = min(a_i, B - E_{i-1}) = min(a_i, Remaining(t_{i-1}))
//
// 其中 a_i 是第 i 层的计划分配份额，E_{i-1} 是进入第 i 层时已经过的时间。
// 由 d_i ≤ G_i ≤ B - E_{i-1} 归纳可得 E_i ≤ B，即端到端总时长恒不超过 B。
package budget

import (
	"math"
	"time"
)

// Mode 决定一层的超时从哪里来。
type Mode int

const (
	// NaiveIndependent 是错误示范：每层使用各自独立的固定超时份额，
	// 计时器从该层进入时重新开始，层与层之间不传递剩余预算。
	NaiveIndependent Mode = iota
	// PropagatedRemaining 是正确做法：每层超时 = min(本层份额, 共享预算剩余)。
	PropagatedRemaining
)

// String 返回模式的中文名/标识。
func (m Mode) String() string {
	switch m {
	case NaiveIndependent:
		return "naive-independent"
	case PropagatedRemaining:
		return "propagated-remaining"
	default:
		return "unknown"
	}
}

// Budget 是一次请求在整条串行链上共享的时间预算。
//
// 它持有一个绝对截止时间；所有层都必须通过 LayerTimeout 向它要超时，
// 而不是各自 time.After(自己的 T_i)。
type Budget struct {
	start    time.Time
	total    time.Duration
	deadline time.Time
}

// New 以 total 作为端到端预算创建预算，截止时间为 now+total。
func New(total time.Duration) *Budget {
	return NewAt(total, time.Now())
}

// NewAt 用注入时钟创建预算，便于确定性测试。
func NewAt(total time.Duration, now time.Time) *Budget {
	return &Budget{start: now, total: total, deadline: now.Add(total)}
}

// Total 返回预算总额 B。
func (b *Budget) Total() time.Duration { return b.total }

// Start 返回预算起点。
func (b *Budget) Start() time.Time { return b.start }

// Deadline 返回共享绝对截止时间。
func (b *Budget) Deadline() time.Time { return b.deadline }

// Elapsed 返回 now 时刻相对预算起点已经过的时间 E。
func (b *Budget) Elapsed(now time.Time) time.Duration { return now.Sub(b.start) }

// Remaining 返回 now 时刻距共享截止还剩的时间 R = B - E；过期后为负值。
func (b *Budget) Remaining(now time.Time) time.Duration { return b.deadline.Sub(now) }

// LayerTimeout 推导第 i 层实际可用的超时 G_i。
//
// share 是该层的计划分配份额 a_i（方案里配置的那一层预算）。
// 返回 min(share, Remaining(now))：既不超过该层份额，也不超过整条请求
// 的剩余预算。剩余预算不足时返回值可能 <=0，调用方应立即结束该层。
func (b *Budget) LayerTimeout(share time.Duration, now time.Time) time.Duration {
	r := b.Remaining(now)
	if share < r {
		return share
	}
	return r
}

// Scheme 是一组分配方案：n 层各有一个预算份额（在朴素模式下同时也是
// 该层的独立超时 T_i）。
type Scheme struct {
	Name   string          `json:"name"`
	Note   string          `json:"note"`
	Shares []time.Duration `json:"-"` // 用时序结构输出，JSON 层转 MS
}

// Sum 返回分配合计 Σ a_i。
//
// 在朴素独立计时模型下，这就是整条链的最坏总预算上界 B_naive。
func (s Scheme) Sum() time.Duration {
	var sum time.Duration
	for _, a := range s.Shares {
		sum += a
	}
	return sum
}

// MS 把时长切片转成毫秒整数（报告与 JSON 用）。
func MS(ds []time.Duration) []int64 {
	out := make([]int64, len(ds))
	for i, d := range ds {
		out[i] = d.Milliseconds()
	}
	return out
}

// Interval 计算第 i 层在给定各层下限 floors 与可用总额 cap 下的
// 可行分配区间 [lo, hi]：
//
//	lo_i = l_i                          （该层正常负载所需下限）
//	hi_i = cap - Σ_{j≠i} l_j            （其他层都保下限后，最多能给它多少）
//
// cap 通常是 B - δ（扣除链路开销预留 δ 后的可用预算）。
// 返回 ok=false 表示下限之和已超过 cap，可行域为空。
func Interval(i int, floors []time.Duration, cap time.Duration) (lo, hi time.Duration, ok bool) {
	if i < 0 || i >= len(floors) {
		return 0, 0, false
	}
	var others time.Duration
	for j, f := range floors {
		if j != i {
			others += f
		}
	}
	lo = floors[i]
	hi = cap - others
	return lo, hi, hi >= lo && lo >= 0
}

// Feasible 判断整个分配向量是否落在耦合可行域内：
// 每一层 a_i >= floors[i] 且 Σ a_i <= cap。
// 注意：各层单独落在自己的 [lo_i, hi_i] 里并不足以保证可行——
// 联合约束 Σ a_i <= cap 会把"每层都取高值"的方案排除。
func Feasible(shares, floors []time.Duration, cap time.Duration) bool {
	if len(shares) != len(floors) {
		return false
	}
	var sum time.Duration
	for i, a := range shares {
		if a < floors[i] {
			return false
		}
		sum += a
	}
	return sum <= cap
}

// StageModel 是一次串行链核算的确定性结果（不依赖真实时钟）。
type StageModel struct {
	Total     time.Duration   // 核算端到端总时长 L
	Occupied  []time.Duration // 每层实际占用 d_i = min(w_i, G_i)
	Granted   []time.Duration // 每层实际获得的超时 G_i
	TimedOut  []bool          // 该层工作时长是否超过授予超时
	BudgetHit bool            // 传播模式下是否有层被共享剩余预算钳制
}

// ModelChain 用确定性的每层工作时长 work 核算串行链在指定模式下的行为。
//
//   - NaiveIndependent：G_i = shares[i]，各层互不相关；
//   - PropagatedRemaining：G_i = min(shares[i], B-E_{i-1})，逐轮递推。
//
// 这是压测引擎的代数镜像，用于在单元测试里严格证明叠加与传播不变量。
func ModelChain(shares, work []time.Duration, mode Mode, total time.Duration) StageModel {
	n := len(shares)
	res := StageModel{
		Occupied: make([]time.Duration, n),
		Granted:  make([]time.Duration, n),
		TimedOut: make([]bool, n),
	}
	var elapsed time.Duration
	for i := 0; i < n; i++ {
		var grant time.Duration
		switch mode {
		case NaiveIndependent:
			grant = shares[i]
		case PropagatedRemaining:
			remaining := total - elapsed
			grant = minDur(shares[i], remaining)
			if grant < 0 {
				grant = 0
			}
			if shares[i] > remaining {
				res.BudgetHit = true
			}
		}
		res.Granted[i] = grant
		w := work[i]
		if w > grant {
			res.Occupied[i] = grant
			res.TimedOut[i] = true
		} else {
			res.Occupied[i] = w
		}
		elapsed += res.Occupied[i]
	}
	res.Total = elapsed
	return res
}

func minDur(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// Percentile 对已排序的毫秒样本取最近秩分位数（p∈(0,100]）。
func PercentileSorted(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[n-1]
	}
	idx := int(math.Ceil(p/100*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}
