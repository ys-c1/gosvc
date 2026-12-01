// Package saga 在裸补偿之外提供"补偿 + 回查"：
// 每次补偿后不信任返回值，而是调用 Verify 核对真实状态；不一致则按固定
// 间隔重试，次数用尽仍不一致时通过 Alert 强制上报，绝不吞错。
package saga

import (
	"fmt"
	"time"

	"gosvc/internal/ledger"
)

// Clock 抽象等待，测试里可换成虚拟时钟。
type Clock interface {
	Sleep(d time.Duration)
	Now() time.Time
}

type realClock struct{}

func (realClock) Sleep(d time.Duration) { time.Sleep(d) }
func (realClock) Now() time.Time        { return time.Now() }

// Config 是补偿器参数。
type Config struct {
	Rechecks int                 // 首次补偿之外的回查重试次数，0 表示只补偿不回查
	Interval time.Duration       // 每次重试之间的间隔
	Clock    Clock               // 默认真实时钟
	Alert    func(report Report) // 次数用尽仍不一致时的强制上报通道
}

// Report 是一笔补偿的完整结论，无论成功失败都留痕。
type Report struct {
	Ref       string
	OK        bool
	Attempts  int           // 实际补偿调用次数（含首次）
	Window    time.Duration // 从首次补偿到状态核对一致（或放弃）的实测时长
	FinalDiff int           // 放弃时账面与流水的残差，成功为 0
	Reported  bool          // 是否触发了失败上报
	LastErr   string
}

// Compensator 执行带强制上报的补偿回查。
type Compensator struct {
	cfg Config
}

// New 建补偿器。
func New(cfg Config) *Compensator {
	if cfg.Clock == nil {
		cfg.Clock = realClock{}
	}
	return &Compensator{cfg: cfg}
}

// Refund 对一笔退款做补偿回查。
// fault 控制每次补偿尝试是否故障（nil 表示永不故障）；verify 回查账面与
// 流水是否一致。返回的 Report 是最终结论；失败时 Alert 一定被调用（若配置了）。
func (c *Compensator) Refund(l *ledger.Ledger, acct string, amt int, ref string, fault *ledger.Fault) Report {
	start := c.cfg.Clock.Now()
	undo := func() error {
		fail := fault != nil && fault.Fail() // 每次尝试恰好一次故障判定
		return l.Refund(acct, amt, ref, fail)
	}
	verify := func() (int, bool) {
		_, _, diff, _ := l.Reconcile(acct)
		return diff, diff == 0
	}

	var lastErr string
	// 总尝试次数 = 1 次补偿 + Rechecks 次回查重试。
	for attempt := 1; attempt <= c.cfg.Rechecks+1; attempt++ {
		if err := undo(); err != nil {
			lastErr = err.Error()
		}
		// 关键：不看 undo 的返回值，以真实状态回查为准。
		if _, ok := verify(); ok {
			return Report{
				Ref: ref, OK: true, Attempts: attempt,
				Window: c.cfg.Clock.Now().Sub(start), FinalDiff: 0,
			}
		}
		if attempt <= c.cfg.Rechecks {
			c.cfg.Clock.Sleep(c.cfg.Interval)
		}
	}

	diff, _ := verify()
	if lastErr == "" {
		lastErr = fmt.Sprintf("回查 %d 次后账面与流水仍差 %d", c.cfg.Rechecks, diff)
	}
	rep := Report{
		Ref: ref, OK: false, Attempts: c.cfg.Rechecks + 1,
		Window: c.cfg.Clock.Now().Sub(start), FinalDiff: diff,
		LastErr: lastErr,
	}
	if c.cfg.Alert != nil {
		// 先标记再上报，保证接收方拿到完整结论。
		rep.Reported = true
		c.cfg.Alert(rep)
	}
	return rep
}
