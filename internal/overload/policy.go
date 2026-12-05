package overload

// Mode 选择准入与调度机制。
type Mode string

const (
	// ModeFlat 不分级：无域级准入，全部请求进入同一条共享 DB 池，池内 FIFO。
	ModeFlat Mode = "flat"
	// ModeTiered 分级：预算阶梯按 D_N 前缀整域摘除 + 域令牌桶 + 池内严格优先级。
	ModeTiered Mode = "tiered"
	// ModeSwap 对照：物理机制与 flat 完全相同，仅交换两个域的 tier 标签。
	ModeSwap Mode = "flat-swap"
	// ModeQuota 机制对照：只做按级令牌桶限流，不激活降级摘域（用于证明
	// 纯按级限流会把压力摊给各 tier，而整域摘除才能让非核心「整体不可用」）。
	ModeQuota Mode = "quota"
)

// TokenBucket 是连续时间令牌桶（与 internal/mw.Bucket 同一语义，
// 但以仿真毫秒为时钟，便于确定性复算）。
type TokenBucket struct {
	rate     float64 // 令牌/秒
	capacity float64
	tokens   float64
	lastMS   float64
}

// NewTokenBucket 建桶；初始满桶（允许启动突发）。
func NewTokenBucket(ratePerSec, capacityTokens float64, nowMS float64) *TokenBucket {
	if capacityTokens <= 0 {
		capacityTokens = ratePerSec
	}
	return &TokenBucket{rate: ratePerSec, capacity: capacityTokens, tokens: capacityTokens, lastMS: nowMS}
}

// Allow 推进时钟并尝试取 1 个令牌；取不到返回 false（调用方记 429）。
func (b *TokenBucket) Allow(nowMS float64) bool {
	dt := (nowMS - b.lastMS) / 1000.0
	if dt > 0 {
		b.tokens += dt * b.rate
		if b.tokens > b.capacity {
			b.tokens = b.capacity
		}
		b.lastMS = nowMS
	}
	if b.tokens >= 1 {
		b.tokens -= 1
		return true
	}
	return false
}

// LadderController 是压力反馈的降级阶梯控制器。
//
// 每个控制周期（默认 200ms）用「自实验开始的累计到达率」估计各域需求
// （长窗口均值随时间快速收敛，避免短窗口 Poisson 噪声让 k 在边界抖动），
// 然后用与 PlannedK 相同的预算行走求候选前缀长度 cand；升档（多摘域）
// 立即生效（RaiseConfirm=1，过载保护优先），降档需连续 DecreaseConfirm
// 个周期一致（滞回）。控制器只决定 k = D_N[0:k] 被整域摘除。
type LadderController struct {
	cfg *Config
	cat *Catalog

	k int // 当前激活前缀长度

	cum []int64 // 各域自场景开始的累计到达数

	pendingRaise int
	raiseStreak  int
	pendingLower int
	lowerStreak  int

	Trace []LadderTrace
}

// LadderTrace 记录一个控制周期的决策快照（写 ladder-events.jsonl）。
type LadderTrace struct {
	ScenarioID string    `json:"scenario"`
	TimeMS     float64   `json:"t_ms"`
	K          int       `json:"k_active"`
	CandidateK int       `json:"k_candidate"`
	Event      string    `json:"event"` // observe / raise / lower
	BudgetB    float64   `json:"budget_b_ms_per_s"`
	EstWork    float64   `json:"est_work_ms_per_s"`
	QPS        []float64 `json:"qps_estimates"` // 各域累计平均到达 QPS
	ActiveIDs  []string  `json:"active_set"`
}

// NewLadderController 建控制器。
func NewLadderController(cfg *Config, cat *Catalog) *LadderController {
	n := len(cat.Domains)
	return &LadderController{
		cfg: cfg, cat: cat,
		cum: make([]int64, n),
	}
}

// CountArrival 在请求到达准入层时记账（无论后续是否被摘/限流）。
func (c *LadderController) CountArrival(domainIdx int) { c.cum[domainIdx]++ }

// K 返回当前激活摘除前缀长度。
func (c *LadderController) K() int { return c.k }

// ActiveSet 返回当前被摘除的域 ID 有序列表。
func (c *LadderController) ActiveSet() []string {
	out := make([]string, 0, c.k)
	for i := 0; i < c.k; i++ {
		out = append(out, c.cat.Domains[i].ID)
	}
	return out
}

// Control 在控制周期边界调用；nowMS 为当前仿真时间。
func (c *LadderController) Control(nowMS float64) {
	elapsedS := nowMS / 1000.0
	if elapsedS <= 0 {
		elapsedS = c.cfg.ControlIntervalS
	}
	qps := make([]float64, len(c.cat.Domains))
	estWork := 0.0
	for i, d := range c.cat.Domains {
		qps[i] = float64(c.cum[i]) / elapsedS
		estWork += qps[i] * d.HoldMS
	}

	B := c.cfg.BudgetB()
	// 预算行走：找最小 k 使摘除前缀后剩余工作量 ≤ B。
	remain := estWork
	cand := len(c.cat.Domains)
	for i := 0; i < len(c.cat.Domains); i++ {
		if remain <= B+1e-9 {
			cand = i
			break
		}
		remain -= qps[i] * c.cat.Domains[i].HoldMS
		if remain <= B+1e-9 {
			cand = i + 1
			break
		}
	}
	if cand > len(c.cat.Domains) {
		cand = len(c.cat.Domains)
	}

	ev := "observe"
	if cand > c.k {
		if cand == c.pendingRaise {
			c.raiseStreak++
		} else {
			c.pendingRaise = cand
			c.raiseStreak = 1
		}
		c.pendingLower = 0
		c.lowerStreak = 0
		if c.raiseStreak >= c.cfg.RaiseConfirm {
			c.k = cand
			ev = "raise"
			c.raiseStreak = 0
		}
	} else if cand < c.k {
		if cand == c.pendingLower {
			c.lowerStreak++
		} else {
			c.pendingLower = cand
			c.lowerStreak = 1
		}
		c.pendingRaise = 0
		c.raiseStreak = 0
		if c.lowerStreak >= c.cfg.DecreaseConfirm {
			c.k = cand
			ev = "lower"
			c.lowerStreak = 0
		}
	} else {
		c.pendingRaise = 0
		c.raiseStreak = 0
		c.pendingLower = 0
		c.lowerStreak = 0
	}

	trace := LadderTrace{
		TimeMS: nowMS, K: c.k, CandidateK: cand, Event: ev,
		BudgetB: B, EstWork: estWork,
		QPS:       qps,
		ActiveIDs: c.ActiveSet(),
	}
	c.Trace = append(c.Trace, trace)
}
