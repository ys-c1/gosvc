package degrade

import (
	"math"
	"time"
)

// 本文件把“降级返回旧值时错误率 = 数据变化率 × 缓存年龄”写成可计算、
// 可复核的形式，并明确它与精确值的定义域边界。
//
// 符号：
//
//	λ = 数据变化率（次/单位时间）
//	A = 降级返回的缓存条目的年龄
//	λA = 期望变化次数
//
// 旧值判定：一条降级响应“错误”，当且仅当它返回的值在观众看到时已经不是
// 当前值，即该键在 (now-A, now] 内发生过至少一次变化。
//
// 若变化是强度 λ 的泊松过程，则
//
//	p(A) = P[N(A) ≥ 1] = 1 - e^{-λA}
//
// 而题目给的一阶式
//
//	ε_lin(A) = λA
//
// 正是 p(A) 在 λA→0 时的一阶展开：ε_lin = p + O((λA)^2)。
// 当 λA 很小（例如 λA ≤ 0.1）时两者可视为相等；当 λA 跨过 1 时，
// 线性式会超过 1（概率不可能超过 1），必须改用精确式。
// 这就是“先证明错误率 = 变化率 × 缓存年龄”之后必须补上的适用边界。

// ExpectedChanges 返回一条年龄为 age 的旧值上期望发生的变化次数 λA。
func (i Interface) ExpectedChanges(age time.Duration) float64 {
	return perDuration(i.ChangePerMin, age)
}

// ErrorRateLinear 是题目的一阶式：ε_lin = λ · A。
func (i Interface) ErrorRateLinear(age time.Duration) float64 {
	return i.ExpectedChanges(age)
}

// ErrorRateExact 是泊松过程的精确旧值概率：1 - e^{-λA}。
func (i Interface) ErrorRateExact(age time.Duration) float64 {
	return 1 - math.Exp(-i.ExpectedChanges(age))
}

// ErrorRate 返回该接口在 age 下的旧值错误率（精确式）。
func (i Interface) ErrorRate(age time.Duration) float64 { return i.ErrorRateExact(age) }

// LinearOverflow 报告线性式是否已超出 [0,1] 定义域（λA > 1）。
func (i Interface) LinearOverflow(age time.Duration) bool {
	return i.ErrorRateLinear(age) > 1
}

// FirstOrderGap 返回精确式相对线性式的绝对差 |p - λA|，
// 用于量化“一阶近似在多大年龄上还站得住”。
func (i Interface) FirstOrderGap(age time.Duration) float64 {
	return math.Abs(i.ErrorRateExact(age) - i.ErrorRateLinear(age))
}

// perDuration 把“每分钟 λ”换算到任意时长。
func perDuration(perMin float64, d time.Duration) float64 {
	return perMin * d.Minutes()
}
