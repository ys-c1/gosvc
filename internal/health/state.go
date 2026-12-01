package health

import "sync"
import "time"

// State 是就绪判定的三段状态。
//
// 三态不是二值开关：Unknown 表示“首轮依赖检查尚未完成、尚无结论”，
// 它既不是“全过”（Ready），也不是“有失败”（Unhealthy）。
type State string

const (
	// StateUnknown 启动瞬间：检查还在跑，Tracker 从未收到过一轮完整结果。
	StateUnknown State = "unknown"
	// StateReady 最近一轮检查已完成，且全部依赖检查通过（就绪判定 = 依赖检查全过）。
	StateReady State = "ready"
	// StateUnhealthy 最近一轮检查已完成，且至少一个依赖返回错误或超时。
	StateUnhealthy State = "unhealthy"
)

// Valid 报告状态是否为三态之一。
func (s State) Valid() bool {
	switch s {
	case StateUnknown, StateReady, StateUnhealthy:
		return true
	default:
		return false
	}
}

// Ready 只有 Ready 才允许接流量。Unknown 与 Unhealthy 都不可接，
// 但二者的语义与后续动作完全不同（见 rollout 包的判定表）。
func (s State) Ready() bool { return s == StateReady }

// CheckResult 是单个依赖在一轮检查里的结果明细。
type CheckResult struct {
	Name     string        `json:"name"`
	Status   string        `json:"status"` // ok | error | timeout
	Detail   string        `json:"detail,omitempty"`
	Duration time.Duration `json:"duration,omitempty"`
}

// RoundReport 是一轮依赖聚合检查的完整结论。
type RoundReport struct {
	Round    int               `json:"round"`
	At       time.Time         `json:"at"`
	Duration time.Duration     `json:"duration"`
	State    State             `json:"state"` // 该轮结束后 Tracker 的状态
	Total    int               `json:"total"`
	Passed   int               `json:"passed"`
	Checks   map[string]string `json:"checks"` // name -> ok / 错误信息 / timeout
	Results  []CheckResult     `json:"results,omitempty"`
}

// Tracker 持有服务当前的三段就绪状态。
//
// 零值不可用，请用 NewTracker 构造。初始状态恒为 Unknown：
// 在第一次 Observe 之前，任何读取方都只能看到 Unknown，
// 从而保证“启动瞬间检查未完成时状态是未知，而不是不健康”。
type Tracker struct {
	mu        sync.RWMutex
	state     State
	last      *RoundReport
	startedAt time.Time
	round     int
}

// NewTracker 建一个处于 Unknown 的 Tracker。
func NewTracker() *Tracker {
	return &Tracker{state: StateUnknown, startedAt: time.Now()}
}

// StartedAt 返回 Tracker 创建时刻（近似进程启动/健康子系统启动时刻）。
func (t *Tracker) StartedAt() time.Time {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.startedAt
}

// State 返回当前三段状态。
func (t *Tracker) State() State {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.state
}

// Snapshot 返回当前状态与最近一轮报告（首轮未完成时报告为 nil）。
func (t *Tracker) Snapshot() (State, *RoundReport) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.last == nil {
		return t.state, nil
	}
	cp := *t.last
	return t.state, &cp
}

// StateFromDetail 实现就绪判定：一轮检查里所有依赖明细均为 "ok" 才是 Ready；
// 任一为错误信息或 "timeout" 即为 Unhealthy。空依赖集视为全过。
func StateFromDetail(detail map[string]string) State {
	for _, v := range detail {
		if v != "ok" {
			return StateUnhealthy
		}
	}
	return StateReady
}

// Observe 录入一轮聚合检查结果并推进状态机。
// Unknown 只存在于首轮 Observe 之前；首轮结论一旦给出，状态只在
// Ready 与 Unhealthy 之间随最新一轮结果迁移（真实失败可恢复）。
func (t *Tracker) Observe(r RoundReport) State {
	st := StateFromDetail(r.Checks)
	// 无论调用方是否填了 Total/Passed，都以明细为准补齐，
	// 保证 Snapshot / /readyz 报文中的计数与 Checks 自洽。
	r.Total = len(r.Checks)
	passed := 0
	for _, v := range r.Checks {
		if v == "ok" {
			passed++
		}
	}
	r.Passed = passed
	r.State = st
	t.mu.Lock()
	defer t.mu.Unlock()
	t.round = r.Round
	last := r
	t.last = &last
	t.state = st
	return st
}

// Round 返回已完成的轮数。
func (t *Tracker) Round() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.round
}
