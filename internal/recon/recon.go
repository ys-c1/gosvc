// Package recon 跑多组补偿回查的对账实验：
// 确定性故障给出可复现的窗口与差值，蒙特卡洛给出失败率与残差分布。
package recon

import (
	"fmt"
	"math/rand"
	"time"

	"gosvc/internal/ledger"
	"gosvc/internal/saga"
)

// GroupResult 是一组（一个回查次数配置）的对账结论。
type GroupResult struct {
	Rechecks       int           // 回查次数 N
	Trials         int           // 试验笔数
	ResidualCount  int           // 最终仍有差异的笔数（账面≠流水）
	ResidualSum    int           // 仍有差异笔的差值之和（负数，单位分）
	MaxWindow      time.Duration // 最大不一致窗口
	AvgWindow      time.Duration // 平均窗口（仅统计当组内恢复的笔）
	AlertCount     int           // 强制上报次数，应等于 ResidualCount
	MaxAttempts    int           // 实际补偿调用次数上限
	JournalEntries int           // 流水总笔数（核对无重复写）
}

// virtualClock 记录虚拟流逝时间，蒙特卡洛里不真正 sleep。
type virtualClock struct{ t time.Time }

func (c *virtualClock) Sleep(d time.Duration) { c.t = c.t.Add(d) }
func (c *virtualClock) Now() time.Time        { return c.t }

func newSeededFault(seed int64, p float64) *ledger.Fault {
	r := rand.New(rand.NewSource(seed))
	return ledger.NewFaultProb(p, r.Float64)
}

// runOne 跑一笔：开户 1000、扣款 100、再退款补偿 100，回查 N 次。
// 返回补偿结论、残差与流水笔数。
func runOne(fault *ledger.Fault, n int, interval time.Duration, clock saga.Clock, alert *int) (saga.Report, int, int) {
	lg := ledger.New(fault)
	lg.OpenAccount("acct", 1000)
	_ = lg.Debit("acct", 100, "ref")
	comp := saga.New(saga.Config{
		Rechecks: n, Interval: interval, Clock: clock,
		Alert: func(saga.Report) { *alert++ },
	})
	rep := comp.Refund(lg, "acct", 100, "ref", fault)
	_, _, diff, entries := lg.Reconcile("acct")
	return rep, diff, entries
}

// RunDeterministic 用"前 failK 次补偿必失败、之后必成功"的确定性故障，
// 给出每组可复现的窗口。failK 超过该组总尝试次数时，该组最终仍有残差。
func RunDeterministic(ns []int, interval time.Duration, failK int) []GroupResult {
	out := make([]GroupResult, 0, len(ns))
	for _, n := range ns {
		alerts := 0
		// 真时钟：窗口需要真实测量（每组最多 1 秒）。
		rep, diff, entries := runOne(ledger.NewFaultFirstK(failK), n, interval, nil, &alerts)
		g := GroupResult{
			Rechecks: n, Trials: 1, AlertCount: alerts, MaxAttempts: rep.Attempts,
			MaxWindow: rep.Window, AvgWindow: rep.Window, JournalEntries: entries,
		}
		if !rep.OK {
			g.ResidualCount = 1
			g.ResidualSum = diff
		}
		out = append(out, g)
	}
	return out
}

// RunMonteCarlo 每组 trials 笔，每笔独立故障概率 p，虚拟时钟统计窗口。
func RunMonteCarlo(ns []int, interval time.Duration, p float64, trials int, baseSeed int64) []GroupResult {
	out := make([]GroupResult, 0, len(ns))
	for gi, n := range ns {
		g := GroupResult{Rechecks: n, Trials: trials}
		var windowSum time.Duration
		var healed int
		for i := 0; i < trials; i++ {
			seed := baseSeed + int64(gi)*1_000_000 + int64(i)
			clock := &virtualClock{}
			alerts := 0
			rep, diff, entries := runOne(newSeededFault(seed, p), n, interval, clock, &alerts)
			g.AlertCount += alerts
			g.JournalEntries += entries
			if rep.Attempts > g.MaxAttempts {
				g.MaxAttempts = rep.Attempts
			}
			if rep.Window > g.MaxWindow {
				g.MaxWindow = rep.Window
			}
			if !rep.OK {
				g.ResidualCount++
				g.ResidualSum += diff
			} else {
				healed++
				windowSum += rep.Window
			}
		}
		if healed > 0 {
			g.AvgWindow = windowSum / time.Duration(healed)
		} else {
			g.AvgWindow = -1 // 当组无一笔恢复，窗口为永久
		}
		out = append(out, g)
	}
	return out
}

// FormatGroup 格式化一行对账结论。
func FormatGroup(g GroupResult) string {
	avg := "永久"
	if g.AvgWindow >= 0 {
		avg = g.AvgWindow.Round(time.Millisecond).String()
	}
	return fmt.Sprintf(
		"N=%d 试验=%d 差异笔数=%d 差值合计=%d 上报=%d 最大窗口=%s 平均窗口=%s 最多尝试=%d",
		g.Rechecks, g.Trials, g.ResidualCount, g.ResidualSum, g.AlertCount,
		g.MaxWindow.Round(time.Millisecond), avg, g.MaxAttempts,
	)
}
