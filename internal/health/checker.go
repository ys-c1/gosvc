package health

import (
	"context"
	"sync/atomic"
	"time"
)

// Checker 按固定间隔跑依赖聚合检查，并把每轮结论录入 Tracker。
// 第一轮在 Start 时立即执行：在它完成之前，Tracker 保持 Unknown。
type Checker struct {
	checks   map[string]Check
	timeout  time.Duration
	interval time.Duration
	tracker  *Tracker
	onRound  func(RoundReport)
	round    atomic.Int64
}

// CheckerOption 调整 Checker。
type CheckerOption func(*Checker)

// WithInterval 设置轮询间隔（默认 10ms，仅用于演示/测试的紧凑节奏；
// 生产环境通常取 1s~10s）。
func WithInterval(d time.Duration) CheckerOption {
	return func(c *Checker) { c.interval = d }
}

// WithOnRound 注册每轮完成回调（用于证据采集/观测）。
func WithOnRound(fn func(RoundReport)) CheckerOption {
	return func(c *Checker) { c.onRound = fn }
}

// NewChecker 建检查器。timeout 是单个检查的超时（示例取 50ms / 200ms）。
func NewChecker(checks map[string]Check, timeout time.Duration, tr *Tracker, opts ...CheckerOption) *Checker {
	c := &Checker{
		checks:   checks,
		timeout:  timeout,
		interval: 10 * time.Millisecond,
		tracker:  tr,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// RunOnce 同步跑一轮检查并更新 Tracker，返回该轮报告。
func (c *Checker) RunOnce() RoundReport {
	n := int(c.round.Add(1))
	start := time.Now()
	// Aggregate 的布尔结论与 detail 同义；状态统一由 Tracker.Observe
	// 依据明细（StateFromDetail）判定，保证“就绪 = 全过”只有一个事实来源。
	_, detail := Aggregate(c.checks, c.timeout)
	rep := RoundReport{
		Round:    n,
		At:       start,
		Duration: time.Since(start),
		Total:    len(c.checks),
		Checks:   detail,
	}
	passed := 0
	results := make([]CheckResult, 0, len(detail))
	for name, status := range detail {
		cr := CheckResult{Name: name, Status: status}
		if status == "ok" {
			passed++
			cr.Status = "ok"
		} else if status == "timeout" {
			cr.Status = "timeout"
			cr.Detail = "check timeout"
		} else {
			cr.Status = "error"
			cr.Detail = status
		}
		results = append(results, cr)
	}
	rep.Passed = passed
	rep.Results = results
	// Observe 会依据明细判定状态；把返回的状态回填到本报告，
	// 这样 OnRound 回调与外部采集看到的 State 与 Tracker 内一致。
	rep.State = c.tracker.Observe(rep)
	if c.onRound != nil {
		c.onRound(rep)
	}
	return rep
}

// Start 立即跑首轮，随后“每轮结束后间隔 interval”再跑下一轮，
// 直到 ctx 取消。轮次不重叠、不堆积，节奏与 rollout 的虚拟时间线一致。
func (c *Checker) Start(ctx context.Context) {
	c.RunOnce()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.interval):
			c.RunOnce()
		}
	}
}

// RunUntilReady 启动周期检查并等到 Tracker 进入 Ready 或超时；返回是否达成。
// 用于测试与证据脚本等待“启动完成”，不改变状态机语义。
func (c *Checker) RunUntilReady(parent context.Context, deadline time.Duration) bool {
	ctx, cancel := context.WithTimeout(parent, deadline)
	defer cancel()
	go c.Start(ctx)
	t := time.NewTicker(2 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return c.tracker.State() == StateReady
		case <-t.C:
			if c.tracker.State() == StateReady {
				return true
			}
		}
	}
}
