package keysrc

import "math"

// 本文件把题目要求的第一部分落成可计算的命题：
//
//	失效比例 = 重复提交间隔分布落在“键变化区间”内的比例
//
// 对量化时间戳键 K_r(t)=⌊t/r⌋（r 为时间戳粒度，毫秒键 r=1ms，秒键 r=1000ms），
// 设第一次点击在桶内的相位 φ 在 [0,r) 均匀（等价于桶边界相对点击时刻随机），
// 间隔 δ 的两次点击键不同的条件概率为：
//
//	q_r(δ) = P(K_r(t+δ) ≠ K_r(t) | δ) = min(δ/r, 1)
//
// 推导：写 δ/r = n + f，n=⌊δ/r⌋，f∈[0,1)，x=φ/r∈[0,1)。
// 两桶号之差 = n + 1{x+f ≥ 1}。n≥1（δ≥r）时差至少为 1，键必不同；
// n=0（δ<r）时跨边界的概率就是 f = δ/r。
//
// 于是对间隔分布 F_Δ，理论失效比例 Q = E[q_r(Δ)] = ∫ min(δ/r,1) dF(δ)。
// 当 r 小到小于一切真实连点间隔（题面毫秒时间戳 + 本组最小间隔 100ms）时，
// q_r(δ)=1 对所有 δ>0 成立，“键变化区间”D_r=[r,∞) 覆盖整个间隔支撑，
// Q = P(Δ∈D_r) = 1 —— 这就是“键含时间时必然失效”的概率表述。

// KeyDivergenceProbability 返回固定间隔 deltaMS、桶宽 bucketMS 下的键不同概率。
// bucketMS<=0 表示不量化（原始时间戳），delta>0 时键必不同。
func KeyDivergenceProbability(deltaMS, bucketMS float64) float64 {
	if bucketMS <= 0 {
		if deltaMS > 0 {
			return 1
		}
		return 0
	}
	d := deltaMS / bucketMS
	switch {
	case d >= 1:
		return 1
	case d <= 0:
		return 0
	default:
		return d
	}
}

// IntervalSpec 描述一组点击间隔的分布形态。
type IntervalSpec struct {
	// Kind: fixed（固定间隔）| uniform（[MinMS,MaxMS] 均匀）| mixture（加权混合）
	Kind       string              `json:"kind"`
	DeltaMS    int64               `json:"delta_ms,omitempty"`
	MinMS      int64               `json:"min_ms,omitempty"`
	MaxMS      int64               `json:"max_ms,omitempty"`
	Components []IntervalComponent `json:"components,omitempty"`
}

// IntervalComponent 是混合分布的一个分量（自身可以是 fixed/uniform）。
type IntervalComponent struct {
	Weight float64 `json:"weight"`
	IntervalSpec
}

// TheoreticalQ 按间隔分布规格精确积分 Q = E[q_r(Δ)]。
func (s IntervalSpec) TheoreticalQ(bucketMS float64) float64 {
	switch s.Kind {
	case "fixed":
		return KeyDivergenceProbability(float64(s.DeltaMS), bucketMS)
	case "uniform":
		return uniformQ(s.MinMS, s.MaxMS, bucketMS)
	case "mixture":
		q, wsum := 0.0, 0.0
		for _, c := range s.Components {
			q += c.Weight * c.IntervalSpec.TheoreticalQ(bucketMS)
			wsum += c.Weight
		}
		if wsum > 0 {
			return q / wsum // 权重未归一也能正确加权
		}
		return 0
	default:
		return 0
	}
}

// uniformQ 计算 δ~U[a,b] 时 E[min(δ/B,1)] 的精确值。
func uniformQ(a, b int64, bucketMS float64) float64 {
	af, bf, B := float64(a), float64(b), bucketMS
	if b <= a {
		return KeyDivergenceProbability(af, B)
	}
	if bf <= B {
		// 整段都在一个桶宽内：E[δ]/B = (a+b)/(2B)
		return (af + bf) / (2 * B)
	}
	if af >= B {
		// 整段都超过桶宽：键必变
		return 1
	}
	// 区间跨过桶界 B：[a,B] 段积分 δ/B，[B,b] 段 q=1
	integral := (B*B-af*af)/(2*B) + (bf - B)
	return integral / (bf - af)
}

// SampleQ 用生成的成对间隔样本计算经验分布上的公式代入值（样本分布的 Q）。
func SampleQ(deltas []int64, bucketMS float64) float64 {
	if len(deltas) == 0 {
		return 0
	}
	var sum float64
	for _, d := range deltas {
		sum += KeyDivergenceProbability(float64(d), bucketMS)
	}
	return sum / float64(len(deltas))
}

// BinomialZ 把有限 N 队列的实测重复数与理论期望 n*q 比较，返回标准化偏差 z。
// 用于说明“占比偏差”中有多少来自 1000 客户的有限样本涨落。
func BinomialZ(obs, n int, q float64) float64 {
	if q <= 0 || q >= 1 || n <= 0 {
		return 0
	}
	sd := math.Sqrt(float64(n) * q * (1 - q))
	if sd == 0 {
		return 0
	}
	return (float64(obs) - float64(n)*q) / sd
}

// DeviationPP 返回实测占比相对理论比例的偏差（百分点）。
func DeviationPP(observedShare, q float64) float64 {
	return (observedShare - q) * 100
}

// Round2/4 给报告数字做稳定舍入。
func Round2(x float64) float64 { return math.Round(x*100) / 100 }
func Round4(x float64) float64 { return math.Round(x*1e4) / 1e4 }
