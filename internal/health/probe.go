package health

import (
	"math"
	"time"
)

// 探针家族：存活与就绪必须分开。
//
//   - Liveness（存活探针，/livez）：只证明进程还在运行，不检查任何外部依赖。
//     依赖故障时它仍然 200 —— 这正是题面「数据库断了进程依旧自报健康」的
//     正确行为边界；liveness 失败的处置是重启进程，而不是摘流量。
//   - Readiness（就绪探针，/readyz）：跑同一套依赖检查（Aggregate，带超时 T）。
//     失败的处置是把实例从负载均衡端点集合摘掉（摘流），不重启进程。
//
// 单实例的探针判定用 ProbeState 状态机（连续失败阈值），集群级的同时不健康
// 比例用 RatioGuard 限住，避免共享依赖抖动时全体被同时摘除。

// ProbeStateKind 是单实例就绪状态机的三态。
type ProbeStateKind string

const (
	// ProbeUnknown 启动后尚未拿到足够的探针结果（首轮未完成 / 阈值未达）。
	// 对尚未入池的新实例，Unknown 等价于不放流；不能并入 Ready。
	ProbeUnknown ProbeStateKind = "unknown"
	// ProbeReady 最近连续成功达到 SuccessThreshold，可接流量。
	ProbeReady ProbeStateKind = "ready"
	// ProbeNotReady 连续失败达到 FailureThreshold，应从端点池摘除。
	ProbeNotReady ProbeStateKind = "not_ready"
)

// ProbePolicy 是探针时序与判定阈值。所有时间单位显式传入，便于虚拟时钟复现。
type ProbePolicy struct {
	Period           time.Duration // P：探针周期
	Timeout          time.Duration // T：单次依赖检查超时（必须 < Period）
	FailureThreshold int           // F：连续失败多少次判 NotReady，默认 2
	SuccessThreshold int           // 连续成功多少次判 Ready，默认 1
}

// WithDefaults 补默认阈值并返回规范化后的策略。
func (p ProbePolicy) WithDefaults() ProbePolicy {
	if p.FailureThreshold <= 0 {
		p.FailureThreshold = 2
	}
	if p.SuccessThreshold <= 0 {
		p.SuccessThreshold = 1
	}
	if p.Timeout <= 0 {
		p.Timeout = 2 * time.Second
	}
	return p
}

// AllowedBand 由依赖超时 T 与探针周期 P 之比 rho=T/P 给出
// 「允许同时不健康的实例比例区间」[lo, hi] 与闸门配额系数。
//
// 推导（集群内各实例探针相位均匀错开）：
//
//	每个探针周期 P 内，一次依赖检查最长占用 T（超时即失败）。由占空比/
//	Little 律，任一随机时刻处在「超时暴露窗口」内的实例比例约为 rho = T/P。
//
//	lo = rho：相关下界。失败簇份额不超过 rho 时，其规模与相位重叠的超时
//	足迹同量级，按实例本地故障逐台摘流即可，不必触发集群级保护。
//
//	hi = min(hardCap, F*rho)：摘除上界（比例闸门的单事件配额）。F 次连续
//	失败判定跨过 F 个探针轮次，相关暴露跨度为 F*T/P；hardCap=1/2 是容量
//	硬顶——任一相关事件最多摘除一半实例，保证剩余容量不为零、流量不全掉。
//
// 闸门语义：观测份额 u < lo 视为孤立故障，逐台放行；lo <= u <= hi 为
// 「可容纳的相关降级」，按配额 hi*N 放行摘除并告警；u > hi 判定为共享
// 依赖级事件，冻结后续摘除（fail-open 保留端点）并升级告警。
func AllowedBand(p ProbePolicy) (rho, lo, hi float64) {
	p = p.WithDefaults()
	rho = float64(p.Timeout) / float64(p.Period)
	lo = rho
	hi = math.Min(HardCapacityCap, float64(p.FailureThreshold)*rho)
	return rho, lo, hi
}

// HardCapacityCap 是比例闸门的容量硬顶：任何单次相关事件最多摘除一半实例。
const HardCapacityCap = 0.5

// Transition 记录一次就绪状态迁移，供审计日志与报告逐条核对。
type Transition struct {
	At         time.Time      `json:"at"`
	From       ProbeStateKind `json:"from"`
	To         ProbeStateKind `json:"to"`
	Reason     string         `json:"reason"`
	FailStreak int            `json:"fail_streak"`
}

// ProbeState 是单实例的就绪判定状态机。时间戳由调用方注入，
// 因此同一份策略可以在真实探针循环与确定性回放中复用同一套代码。
type ProbeState struct {
	pol         ProbePolicy
	state       ProbeStateKind
	failStreak  int
	okStreak    int
	transitions []Transition
}

// NewProbeState 建一个初始 Unknown 的状态机。
func NewProbeState(pol ProbePolicy) *ProbeState {
	return &ProbeState{pol: pol.WithDefaults(), state: ProbeUnknown}
}

// State 返回当前三态。
func (s *ProbeState) State() ProbeStateKind { return s.state }

// FailStreak 返回当前连续失败次数。
func (s *ProbeState) FailStreak() int { return s.failStreak }

// OKStreak 返回当前连续成功次数。
func (s *ProbeState) OKStreak() int { return s.okStreak }

// Transitions 返回状态迁移历史（副本）。
func (s *ProbeState) Transitions() []Transition {
	out := make([]Transition, len(s.transitions))
	copy(out, s.transitions)
	return out
}

// Observe 录入一次探针结果：err == nil 表示依赖检查成功。
// 返回本次发生的迁移（未迁移时返回零值）与是否迁移。
//
// 关键语义：Ready 状态下未达 F 的连续失败不改变对外状态（仍是 Ready，
// 与 kubelet readiness failureThreshold 一致）；只有 Ready→NotReady
// 才构成「摘除候选」。Unknown 首次成功即转 Ready（SuccessThreshold=1）；
// Unknown 连续失败达 F 转 NotReady（从未入池，不产生摘除事件）。
func (s *ProbeState) Observe(at time.Time, err error) (Transition, bool) {
	old := s.state
	if err != nil {
		s.failStreak++
		s.okStreak = 0
		switch s.state {
		case ProbeReady:
			if s.failStreak >= s.pol.FailureThreshold {
				s.state = ProbeNotReady
				tr := Transition{At: at, From: old, To: s.state,
					Reason: "consecutive_failures_threshold", FailStreak: s.failStreak}
				s.transitions = append(s.transitions, tr)
				return tr, true
			}
		case ProbeUnknown:
			if s.failStreak >= s.pol.FailureThreshold {
				s.state = ProbeNotReady
				tr := Transition{At: at, From: old, To: s.state,
					Reason: "startup_failures_threshold", FailStreak: s.failStreak}
				s.transitions = append(s.transitions, tr)
				return tr, true
			}
		}
		return Transition{}, false
	}

	s.okStreak++
	s.failStreak = 0
	switch s.state {
	case ProbeNotReady:
		if s.okStreak >= s.pol.SuccessThreshold {
			s.state = ProbeReady
			tr := Transition{At: at, From: old, To: s.state, Reason: "recovered_after_success", FailStreak: 0}
			s.transitions = append(s.transitions, tr)
			return tr, true
		}
	case ProbeUnknown:
		if s.okStreak >= s.pol.SuccessThreshold {
			s.state = ProbeReady
			tr := Transition{At: at, From: old, To: s.state, Reason: "first_success", FailStreak: 0}
			s.transitions = append(s.transitions, tr)
			return tr, true
		}
	}
	return Transition{}, false
}

// GuardDecision 是比例闸门对一个摘除候选的判定。
type GuardDecision struct {
	Admit           bool    // true=允许摘除；false=闸门暂扣（端点保留）
	Correlated      bool    // 候选后集群 NotReady 份额已越过相关下界 lo
	Tripped         bool    // 候选后份额已越过上界 hi（闸门触发）
	AdmittedInBurst int     // 当前事件簇已放行摘除数
	Quota           int     // 单事件簇配额 floor(hi*N)
	UnhealthyRatio  float64 // 候选后的观测份额
}

// RatioGuard 是集群级就绪失败比例闸门：把单次相关事件的实际摘除数
// 限在 Quota=floor(hi*N) 以内，超过配额的候选一律暂扣。
//
// 它是无外部依赖的纯判定器，真实部署中可放在负载均衡/服务网格的
// outlier-ejection 层或编排器的 readiness 聚合层；审计回放与生产
// 探针共用同一套 Band/配额口径。
type RatioGuard struct {
	N        int
	Rho      float64
	Lo       float64
	Hi       float64
	Quota    int
	admitted int
}

// NewRatioGuard 按舰队规模 N 与探针策略建闸门。
func NewRatioGuard(n int, pol ProbePolicy) *RatioGuard {
	rho, lo, hi := AllowedBand(pol)
	return &RatioGuard{
		N:     n,
		Rho:   rho,
		Lo:    lo,
		Hi:    hi,
		Quota: int(math.Floor(hi * float64(n))),
	}
}

// Admitted 返回当前事件簇已放行数。
func (g *RatioGuard) Admitted() int { return g.admitted }

// Decide 对一个 Ready→NotReady 摘除候选做判定。
// notReadyVerdicts 是含本候选在内、当前判定为 NotReady 的实例数。
func (g *RatioGuard) Decide(notReadyVerdicts int) GuardDecision {
	u := 0.0
	if g.N > 0 {
		u = float64(notReadyVerdicts) / float64(g.N)
	}
	d := GuardDecision{
		Quota:           g.Quota,
		UnhealthyRatio:  u,
		Correlated:      u >= g.Lo-1e-12,
		Tripped:         u > g.Hi+1e-12,
		AdmittedInBurst: g.admitted,
	}
	if g.admitted < g.Quota {
		d.Admit = true
		g.admitted++
		d.AdmittedInBurst = g.admitted
	}
	return d
}

// Reset 在舰队恢复全 Ready 后调用，开始下一个相关事件簇的配额计数。
func (g *RatioGuard) Reset() { g.admitted = 0 }

// Live 是存活探针的判定：进程能执行到这里就证明进程存活。
// 刻意不接收任何依赖检查——依赖故障属于就绪问题，不能触发 liveness 重启。
func Live() error { return nil }
