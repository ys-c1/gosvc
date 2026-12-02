package lostwrite_test

import (
	"testing"

	"gosvc/internal/lostwrite/analyze"
	"gosvc/internal/lostwrite/run"
	"gosvc/internal/lostwrite/table"
)

// runSmallExperiment 用零 IO 耗时跑小一轮端到端实验并返回加总核对结果。
func runSmallExperiment(t *testing.T) []analyze.AggReport {
	t.Helper()
	cfg := run.Config{
		Concurrency: []int{2, 20},
		Rounds:      1,
		Cost:        table.ZeroCost(),
		Seed:        42,
	}
	exp := run.Execute(cfg)
	groups := analyze.Run(exp.Ops)
	return analyze.Aggregate(groups)
}
