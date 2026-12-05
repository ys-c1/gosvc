package overload

import (
	"math"
	"sort"
)

// rankData 返回带平均秩的秩数组（处理并列），用于 Spearman 相关。
func rankData(x []float64) []float64 {
	n := len(x)
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return x[idx[a]] < x[idx[b]] })
	ranks := make([]float64, n)
	for i := 0; i < n; {
		j := i + 1
		for j < n && x[idx[j]] == x[idx[i]] {
			j++
		}
		avg := (float64(i) + float64(j-1)) / 2.0 // 0-based 平均秩
		for k := i; k < j; k++ {
			ranks[idx[k]] = avg + 1
		}
		i = j
	}
	return ranks
}

// spearman 计算 Spearman 秩相关系数；样本不足或方差为 0 返回 0。
func spearman(x, y []float64) float64 {
	if len(x) != len(y) || len(x) < 2 {
		return 0
	}
	rx, ry := rankData(x), rankData(y)
	return pearson(rx, ry)
}

// pearson 计算 Pearson 相关系数。
func pearson(x, y []float64) float64 {
	n := len(x)
	if n < 2 || len(y) != n {
		return 0
	}
	var mx, my float64
	for i := 0; i < n; i++ {
		mx += x[i]
		my += y[i]
	}
	mx /= float64(n)
	my /= float64(n)
	var sxx, syy, sxy float64
	for i := 0; i < n; i++ {
		dx := x[i] - mx
		dy := y[i] - my
		sxx += dx * dx
		syy += dy * dy
		sxy += dx * dy
	}
	if sxx == 0 || syy == 0 {
		return 0
	}
	return sxy / math.Sqrt(sxx*syy)
}
