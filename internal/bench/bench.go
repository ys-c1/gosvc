// Package bench 对令牌桶做确定性压测：虚拟时钟逐请求推进，驱动真实的限流中间件。
// 结果与按墙钟跑出的拒绝次数一致，但毫秒内即可完成秒级、分钟级的实验。
package bench

import (
	"fmt"
	"sort"
	"time"

	"gosvc/internal/model"
	"gosvc/internal/mw"
)

// Result 是一次压测的聚合结果。
type Result struct {
	Tier     string
	Rate     float64
	Capacity float64
	Load     float64 // 绝对到达强度，每秒请求数
	Duration time.Duration
	Sent     int
	Rejected int
}

// clock 是可注入的虚拟时钟，供限流中间件读取。
type clock struct{ t time.Time }

func (c *clock) Now() time.Time { return c.t }

// Run 以虚拟时间压测一个桶：请求等间隔到达，每个请求推进时钟后交由真实的
// RateLimitByTenant 中间件判定。首个请求在 t=0 到达，新桶从满容量开始，
// 模拟冷启动后的第一波流量；此后每 step 来一个，窗口末端落在 T。
func Run(name string, l mw.Limit, load float64, d time.Duration) Result {
	res := Result{Tier: name, Rate: l.Rate, Capacity: l.Burst, Load: load, Duration: d}
	if load <= 0 || d <= 0 {
		return res
	}
	step := time.Duration(float64(time.Second) / load)
	if step < 1 {
		step = 1
	}
	// 窗口 [0, T] 内等间隔到达：t=0 一个，之后每 step 一个。
	res.Sent = int(d/step) + 1

	clk := &clock{t: time.Unix(0, 0)}
	limit := mw.RateLimitByTenant(func(string) mw.Limit { return l }, clk.Now)
	h := mw.Chain(func(c *model.Ctx) { c.Resp.Code = 200 }, limit)

	for i := 0; i < res.Sent; i++ {
		if i > 0 {
			clk.t = clk.t.Add(step)
		}
		c := model.NewCtx(&model.Req{Tenant: name, Path: "/bench"})
		h(c)
		if c.Resp.Code == 429 {
			res.Rejected++
		}
	}
	return res
}

// PredictedRejected 是理想令牌桶的解析拒绝数：窗口内共 Sent 个请求，
// 可放行 min(Sent, C+r·T)，故拒绝 max(0, Sent−C−r·T)。
func (r Result) PredictedRejected() int {
	v := float64(r.Sent) - r.Capacity - r.Rate*r.Duration.Seconds()
	if v < 0 {
		return 0
	}
	return int(v + 1e-9)
}

// Allowed 返回放行数。
func (r Result) Allowed() int { return r.Sent - r.Rejected }

// RejectRatio 返回拒绝占比。
func (r Result) RejectRatio() float64 {
	if r.Sent == 0 {
		return 0
	}
	return float64(r.Rejected) / float64(r.Sent)
}

// InferredRate 由单次压测的放行数反解速率：rate ≈ allowed/T。
// 压满时 allowed = C + rT，故 rate ≈ r + C/T：短测把突发容量摊进了速率，
// 高估 C/T；只有 T ≫ C/r 时才收敛到真实 r。
func (r Result) InferredRate() float64 {
	if r.Duration <= 0 {
		return 0
	}
	return float64(r.Allowed()) / r.Duration.Seconds()
}

// CapacityExcess 在已知真实速率的条件下，给出放行数中超出稳态补充的部分，
// 即容量 C ≈ allowed − r·T（压满时）。单次观测无法同时定出 r 与 C。
func (r Result) CapacityExcess(trueRate float64) float64 {
	return float64(r.Allowed()) - trueRate*r.Duration.Seconds()
}

// Pair 是一组速率/容量搭配。
type Pair struct {
	Rate     float64
	Capacity float64
}

// AliasTime 是两组搭配在持续压测下拒绝次数完全相同的时长：
// rej_a−rej_b = −ΔC−Δr·T = 0 ⇒ T* = −ΔC/Δr。
// 仅当 ΔC 与 Δr 反号（高速率配小容量、低速率配大容量）时 T* > 0。
func AliasTime(a, b Pair) (time.Duration, bool) {
	dC := a.Capacity - b.Capacity
	dR := a.Rate - b.Rate
	if dR == 0 {
		return 0, false // 同速率：拒绝数只差常数 ΔC，任何时长都分得开
	}
	t := -dC / dR
	if t <= 0 {
		return 0, false
	}
	return time.Duration(t * float64(time.Second)), true
}

// Distinguishable 报告两组搭配在同一绝对到达强度、时长 d 内能否仅凭拒绝次数区分。
// 要求两侧都已被压满（rejected > 0）：否则“零拒绝”只说明窗口没超出突发额度，
// 不含 (r,C) 信息。压满后差值为 |ΔC+Δr·d|，计数至少差 1 次才可分。
func Distinguishable(a, b Pair, load float64, d time.Duration) bool {
	ra := rejectedAt(a, load, d)
	rb := rejectedAt(b, load, d)
	if ra <= 0 || rb <= 0 {
		return false
	}
	diff := ra - rb
	if diff < 0 {
		diff = -diff
	}
	return diff >= 1-1e-9
}

// rejectedAt 是 Run 的解析形式，返回浮点拒绝数。
func rejectedAt(p Pair, load float64, d time.Duration) float64 {
	if load <= 0 || d <= 0 {
		return 0
	}
	secs := d.Seconds()
	sent := float64(int(load*secs)) + 1
	v := sent - p.Capacity - p.Rate*secs
	if v < 0 {
		return 0
	}
	return v
}

// PairKey 是用于打印的搭配标识。
func (p Pair) String() string { return fmt.Sprintf("(r=%g,C=%g)", p.Rate, p.Capacity) }

// DistinguishablePairs 返回候选中所有在该时长下可区分的无序搭配。
// 对同序候选（如全部 C=5r），差值 |ΔC+Δr·T| 随 T 单调增大，且“压满”也随 T 单调成立，
// 因此这个集合随压测时长增加而单调变宽。反序候选在 T* 处有别名，见 AliasTime。
func DistinguishablePairs(cands []Pair, load float64, d time.Duration) [][2]Pair {
	out := make([][2]Pair, 0, len(cands)*(len(cands)-1)/2)
	for i := 0; i < len(cands); i++ {
		for j := i + 1; j < len(cands); j++ {
			if Distinguishable(cands[i], cands[j], load, d) {
				out = append(out, [2]Pair{cands[i], cands[j]})
			}
		}
	}
	return out
}

// String 输出一行可读结果。
func (r Result) String() string {
	return fmt.Sprintf("%-11s r=%5.0f C=%5.0f load=%6.0f/s %7.1fs sent=%7d rej=%7d pred=%7d  r̂=%7.2f",
		r.Tier, r.Rate, r.Capacity, r.Load, r.Duration.Seconds(), r.Sent, r.Rejected, r.PredictedRejected(),
		r.InferredRate())
}

// SortPairs 便于稳定输出。
func SortPairs(ps [][2]Pair) {
	sort.Slice(ps, func(i, j int) bool {
		if ps[i][0] != ps[j][0] {
			return ps[i][0].Rate < ps[j][0].Rate
		}
		return ps[i][1].Rate < ps[j][1].Rate
	})
}
