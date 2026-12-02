// Package rl 提供按下游调用额度计费的加权限流器与放大系数换算规则。
//
// 背景：批量接口一次入口请求会展开成 W 次下游调用（W = 批量大小 B × 单项系数 f）。
// 普通入口限流每请求只扣 1 个令牌，完全看不到放大系数；本包改为按 W 扣取
// “下游调用额度”，并给出放大系数到请求配额的换算规则集合（每个批量接口一条）。
package rl

import (
	"errors"
	"math"
	"time"
)

// ErrWeightTooLarge 是单次请求的计费重量超过桶容量，任何时刻都不可能放行。
var ErrWeightTooLarge = errors.New("计费重量超过桶容量，需先收紧批量大小")

// Clock 是可注入的时间源，测试用固定时钟替代墙钟。
type Clock func() time.Time

// Limiter 是按重量扣取的令牌桶：容量与速率都以下游调用次数为单位。
// weight=1 时退化为普通入口限流；weight>1 时按放大系数计费。
type Limiter struct {
	capacity float64
	rate     float64
	tokens   float64
	last     time.Time
	now      Clock
}

// New 建桶，capacity/rate 的单位是“下游调用次数/秒”。
func New(capacity, rate float64, now Clock) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{capacity: capacity, rate: rate, tokens: capacity, last: now(), now: now}
}

// Allow 尝试扣取 weight 个调用额度，返回是否放行。
// weight 必须为正且不超过容量，否则返回 ErrWeightTooLarge。
func (l *Limiter) Allow(weight int) (bool, error) {
	if weight <= 0 {
		return false, errors.New("计费重量必须为正")
	}
	w := float64(weight)
	if w > l.capacity {
		return false, ErrWeightTooLarge
	}
	now := l.now()
	l.tokens += now.Sub(l.last).Seconds() * l.rate
	if l.tokens > l.capacity {
		l.tokens = l.capacity
	}
	l.last = now
	if l.tokens < w {
		return false, nil
	}
	l.tokens -= w
	return true, nil
}

// Remaining 返回当前可用的下游调用额度。
func (l *Limiter) Remaining() float64 {
	now := l.now()
	tokens := l.tokens + now.Sub(l.last).Seconds()*l.rate
	if tokens > l.capacity {
		tokens = l.capacity
	}
	return tokens
}

// Rule 是一个批量接口的放大系数与配额换算规则。
// 每个批量接口恰好一条规则；规则数 = 批量接口数。
type Rule struct {
	Endpoint   string  // 批量接口标识
	BatchSize  int     // 每请求批量大小 B
	ItemFactor int     // 单项下游调用系数 f（一个元素触发几次下游调用）
	Share      float64 // 独占下游容量的份额 s，0<s<=1，独占取 1
	Margin     float64 // 安全余量 rho，0<rho<=1，给突发/重试留头，典型 0.8
}

// Weight 是一次入口请求折算的下游调用数 W = B × f，即放大系数。
func (r Rule) Weight() int { return r.BatchSize * r.ItemFactor }

// EffectiveCapacity 是该接口可用的下游容量 C_eff = C × s × rho。
func (r Rule) EffectiveCapacity(downstreamCapacity int) float64 {
	return float64(downstreamCapacity) * r.Share * r.Margin
}

// Quota 是换算出的请求级配额 q = floor(C × s × rho / W)（请求/秒）。
func (r Rule) Quota(downstreamCapacity int) int {
	return int(math.Floor(r.EffectiveCapacity(downstreamCapacity) / float64(r.Weight())))
}

// HardCap 是批量大小硬上限 floor(C × s × rho / f)：
// 超过它的单个请求在任何时刻都放不进桶，必须在入口直接拒绝。
func (r Rule) HardCap(downstreamCapacity int) int {
	return int(math.Floor(r.EffectiveCapacity(downstreamCapacity) / float64(r.ItemFactor)))
}

// NeedsHardCap 报告当前批量大小是否越过硬上限。
func (r Rule) NeedsHardCap(downstreamCapacity int) bool {
	return r.BatchSize > r.HardCap(downstreamCapacity)
}

// Ruleset 是一个批量接口一条规则的集合，规则数等于批量接口数。
type Ruleset []Rule

// Validate 校验规则集合：端点唯一、份额与余量落在 (0,1]。
func (rs Ruleset) Validate() error {
	seen := map[string]bool{}
	for i, r := range rs {
		if r.Endpoint == "" || seen[r.Endpoint] {
			return errors.New("规则端点为空或重复: " + r.Endpoint)
		}
		seen[r.Endpoint] = true
		if r.BatchSize <= 0 || r.ItemFactor <= 0 {
			return errors.New("批量大小与单项系数必须为正")
		}
		if r.Share <= 0 || r.Share > 1 || r.Margin <= 0 || r.Margin > 1 {
			return errors.New("份额与余量必须落在 (0,1]")
		}
		_ = i
	}
	return nil
}

// Downstream 是下游依赖的监控口径与真实计数器。
type Downstream struct {
	Capacity   int // 监控给出的容量上限 C（调用/秒）
	Called     int // 模拟期间实际收到的下游调用数
	Overloaded bool
}

// Call 模拟一次下游调用并按容量判超载。
func (d *Downstream) Call(n int) {
	d.Called += n
	if d.Called > d.Capacity {
		d.Overloaded = true
	}
}

// Result 是一轮批量压测的结果。
type Result struct {
	Endpoint   string
	BatchSize  int
	ItemFactor int
	Weight     int // 放大系数 W = B × f
	Requests   int // 放行的入口请求数
	Rejected   int // 被限流的入口请求数
	Downstream *Downstream
}

// LoadRatio 是下游实际压力相对容量的比值 = W × 放行请求数 / C。
func (r Result) LoadRatio() float64 {
	if r.Downstream == nil || r.Downstream.Capacity == 0 {
		return 0
	}
	return float64(r.Weight*r.Requests) / float64(r.Downstream.Capacity)
}

// DeviationPct 是占比偏差（实际压力超出容量的百分比），未超载为负或 0。
func (r Result) DeviationPct() float64 { return (r.LoadRatio() - 1) * 100 }

// Overload 报告该组是否把下游压过容量。
func (r Result) Overload() bool {
	return r.Downstream != nil && r.Weight*r.Requests > r.Downstream.Capacity
}

// Simulate 对一条批量规则回放 burst 个入口请求。
//
// naive=true 用普通入口限流（每请求扣 1，请求级桶容量 entryQ），
// 用来证明入口限流对放大系数无效；
// naive=false 用按放大系数计费的加权限流（调用额度桶，容量 C、速率 C）。
// 整个回放推进不到一个计费窗口，桶保持满额突发，结果可复现。
func Simulate(r Rule, burst, entryQ, downstreamCapacity int, naive bool, now Clock) Result {
	res := Result{
		Endpoint:   r.Endpoint,
		BatchSize:  r.BatchSize,
		ItemFactor: r.ItemFactor,
		Weight:     r.Weight(),
		Downstream: &Downstream{Capacity: downstreamCapacity},
	}
	var lim *Limiter
	if naive {
		// 普通入口限流：容量/速率按“请求数”计，每请求重量恒为 1。
		lim = New(float64(entryQ), float64(entryQ), now)
	} else {
		// 加权限流：容量/速率按“下游调用数”计，每请求扣 W。
		lim = New(float64(downstreamCapacity), float64(downstreamCapacity), now)
	}
	for i := 0; i < burst; i++ {
		weight := 1
		if !naive {
			weight = r.Weight()
		}
		ok, err := lim.Allow(weight)
		if err != nil {
			// 单请求就超过桶容量：入口硬拒绝，下游一次都不会收到。
			res.Rejected++
			continue
		}
		if !ok {
			res.Rejected++
			continue
		}
		res.Requests++
		res.Downstream.Call(r.Weight())
	}
	return res
}

// MixedResult 是混合流量下的误伤结果：重请求挤占轻请求的共享额度。
type MixedResult struct {
	LightTotal, LightAllowed, LightRejected int
	HeavyTotal, HeavyAllowed, HeavyRejected int
	Downstream                              *Downstream
}

// LightFalseRejectPct 是小批量轻请求被误伤的百分比。
func (m MixedResult) LightFalseRejectPct() float64 {
	if m.LightTotal == 0 {
		return 0
	}
	return float64(m.LightRejected) / float64(m.LightTotal) * 100
}

// SimulateMixed 在同一个限流桶里回放混合流量，先重后轻，
// 展示重批量请求占满下游额度后小批量请求被连带拒绝。
//
// naive=true 用普通入口限流（每请求扣 1，桶容量 entryQ），
// naive=false 用加权限流（每请求扣各自 W，桶容量为下游容量 C）。
func SimulateMixed(heavy, light Rule, heavyN, lightN, entryQ, downstreamCapacity int, naive bool, now Clock) MixedResult {
	var lim *Limiter
	if naive {
		lim = New(float64(entryQ), float64(entryQ), now)
	} else {
		lim = New(float64(downstreamCapacity), float64(downstreamCapacity), now)
	}
	d := &Downstream{Capacity: downstreamCapacity}
	m := MixedResult{
		LightTotal: lightN, HeavyTotal: heavyN, Downstream: d,
	}
	feed := func(r Rule, n int, heavySide bool) {
		for i := 0; i < n; i++ {
			weight := r.Weight()
			if naive {
				weight = 1 // 普通入口限流看不到放大系数，每请求固定扣 1
			}
			ok, err := lim.Allow(weight)
			if err != nil || !ok {
				if heavySide {
					m.HeavyRejected++
				} else {
					m.LightRejected++
				}
				continue
			}
			if heavySide {
				m.HeavyAllowed++
			} else {
				m.LightAllowed++
			}
			d.Call(r.Weight())
		}
	}
	feed(heavy, heavyN, true)
	feed(light, lightN, false)
	return m
}
