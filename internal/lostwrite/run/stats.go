package run

import (
	"gosvc/internal/lostwrite/analyze"
)

// stat 由每事务端到端延迟样本计算百分位与均值（单位微秒）。
func stat(samples []int64) LatencyStat {
	if len(samples) == 0 {
		return LatencyStat{}
	}
	var sum int64
	for _, v := range samples {
		sum += v
	}
	return LatencyStat{
		P50:     analyze.Percentile(samples, 0.50),
		P95:     analyze.Percentile(samples, 0.95),
		P99:     analyze.Percentile(samples, 0.99),
		Max:     analyze.Percentile(samples, 1.0),
		Mean:    float64(sum) / float64(len(samples)),
		Samples: len(samples),
	}
}
