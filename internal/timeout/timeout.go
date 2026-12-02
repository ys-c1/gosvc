// Package timeout 模拟多层调用链的超时层级行为，验证两条定理：
// 一、外层超时必须大于内层超时（加外层自身开销），否则外层先掐断，
// 内层还在跑，用户所见与内层日志对不上；
// 二、逐层放大（约束全部满足）时，各层日志与用户所见必然对齐。
package timeout

import "fmt"

// 层日志的两种结果。
const (
	Success = "SUCCESS"
	Timeout = "TIMEOUT"
)

// Layer 是调用链的一层。Timeout 为本层超时（秒），Overhead 为本层自身开销（秒）。
type Layer struct {
	Name     string
	Timeout  float64
	Overhead float64
}

// Chain 是自外向内排列的调用链，Layers[0] 是最外层（网关），用户只看它的结果。
type Chain struct {
	Layers []Layer
}

// Constraint 是相邻两层间的一条约束：t[outer] > t[inner] + o[outer]。
type Constraint struct {
	Outer, Inner int
	Need         float64 // 内层超时 + 外层开销，外层必须超过它
	Actual       float64 // 外层超时实际值
	OK           bool
}

// Constraints 返回全部约束。条数恒等于层数减一：每条调用边一条。
func (c Chain) Constraints() []Constraint {
	cs := make([]Constraint, 0, len(c.Layers)-1)
	for i := 0; i+1 < len(c.Layers); i++ {
		need := c.Layers[i+1].Timeout + c.Layers[i].Overhead
		cs = append(cs, Constraint{
			Outer: i, Inner: i + 1,
			Need: need, Actual: c.Layers[i].Timeout,
			OK: c.Layers[i].Timeout > need,
		})
	}
	return cs
}

// Span 是一层在一次请求中的追踪记录。
type Span struct {
	Layer    string
	Logged   string  // 本层日志记下的结果
	ReplyAt  float64 // 本层向上返回的时刻
	FinishAt float64 // 本层实际完工的时刻（被掐断后内层仍继续跑）
}

// Trace 是一次请求的全链路追踪，自外向内。
type Trace struct {
	Spans []Span
}

// UserSees 是用户看到的结果，即最外层日志。
func (t Trace) UserSees() string { return t.Spans[0].Logged }

// InnerLog 是最内层服务记下的日志。
func (t Trace) InnerLog() string { return t.Spans[len(t.Spans)-1].Logged }

// Consistent 报告端到端是否一致：用户所见等于最内层日志。
func (t Trace) Consistent() bool { return t.UserSees() == t.InnerLog() }

// AllAgree 报告全链路各层日志是否完全一致。
func (t Trace) AllAgree() bool {
	for _, s := range t.Spans[1:] {
		if s.Logged != t.Spans[0].Logged {
			return false
		}
	}
	return true
}

// CutLayer 返回不一致时首先掐断的层下标（记 TIMEOUT 的层中返回最早的，
// 即墙上时钟里第一个放弃的）；一致时返回 -1。
func (t Trace) CutLayer() int {
	if t.Consistent() {
		return -1
	}
	cut := -1
	for i, s := range t.Spans {
		if s.Logged == Timeout && (cut == -1 || s.ReplyAt < t.Spans[cut].ReplyAt) {
			cut = i
		}
	}
	return cut
}

// Simulate 模拟一次请求：最内层实际工作 w 秒。无取消传播——
// 外层掐断后内层继续跑完，并按自己的超时记自己的日志。
func (c Chain) Simulate(w float64) Trace {
	n := len(c.Layers)
	spans := make([]Span, n)

	// 最内层：完工于 w，但若超过自身超时，在超时点记 TIMEOUT 并向上返回。
	inner := c.Layers[n-1]
	outcome, reply := Success, w
	if w > inner.Timeout {
		outcome, reply = Timeout, inner.Timeout
	}
	spans[n-1] = Span{Layer: inner.Name, Logged: outcome, ReplyAt: reply, FinishAt: w}

	// 自内向外递推：本层预算 = 超时 - 自身开销，等不到就记 TIMEOUT。
	finish := w
	for i := n - 2; i >= 0; i-- {
		l := c.Layers[i]
		arrive := l.Overhead + reply // 内层响应到达本层的时刻
		finish = l.Overhead + finish
		if arrive > l.Timeout {
			outcome, reply = Timeout, l.Timeout // 本层先断，内层还在跑
		} else {
			reply = arrive // 等到内层结果，如实上传
		}
		spans[i] = Span{Layer: l.Name, Logged: outcome, ReplyAt: reply, FinishAt: finish}
	}
	return Trace{Spans: spans}
}

// Report 汇总一组实验：日志一致率、追踪对账与代价指标。
type Report struct {
	Name        string
	Chain       Chain
	Requests    int
	EndsAgree   int            // 端到端一致（用户所见 == 最内层日志）次数
	AllAgree    int            // 全链路各层日志一致次数
	UserTimeout int            // 用户看到超时的次数
	WaitSum     float64        // 用户等待合计（秒）
	Cuts        map[string]int // 不一致时首先掐断的层 -> 次数
}

// Consistency 是端到端日志一致率。
func (r Report) Consistency() float64 { return float64(r.EndsAgree) / float64(r.Requests) }

// TraceConsistency 是追踪对账出的一致率（全链路各层日志一致）。
// 超时只向外传播，二者必然相等；不等即说明日志系统本身有问题。
func (r Report) TraceConsistency() float64 { return float64(r.AllAgree) / float64(r.Requests) }

// Deviation 是占比偏差：不一致请求所占比例。
func (r Report) Deviation() float64 { return 1 - r.Consistency() }

// MeanWait 是用户平均等待秒数。
func (r Report) MeanWait() float64 { return r.WaitSum / float64(r.Requests) }

// UserTimeoutRate 是用户看到超时的比例。
func (r Report) UserTimeoutRate() float64 { return float64(r.UserTimeout) / float64(r.Requests) }

// Run 对给定延迟样本逐条模拟并汇总。
func (c Chain) Run(name string, samples []float64) Report {
	r := Report{Name: name, Chain: c, Cuts: map[string]int{}}
	for _, w := range samples {
		tr := c.Simulate(w)
		r.Requests++
		r.WaitSum += tr.Spans[0].ReplyAt
		if tr.UserSees() == Timeout {
			r.UserTimeout++
		}
		if tr.Consistent() {
			r.EndsAgree++
		}
		if tr.AllAgree() {
			r.AllAgree++
		}
		if cut := tr.CutLayer(); cut >= 0 {
			r.Cuts[c.Layers[cut].Name]++
		}
	}
	return r
}

// String 打印一行汇总。
func (r Report) String() string {
	cs := r.Chain.Constraints()
	ok := 0
	for _, c := range cs {
		if c.OK {
			ok++
		}
	}
	return fmt.Sprintf("%-14s 层数=%d 约束满足=%d/%d 日志一致率=%.1f%% 追踪一致率=%.1f%% 用户超时率=%.1f%% 平均等待=%.2fs",
		r.Name, len(r.Chain.Layers), ok, len(cs),
		r.Consistency()*100, r.TraceConsistency()*100,
		r.UserTimeoutRate()*100, r.MeanWait())
}
