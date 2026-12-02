// Package run 编排丢写实验：五张表、四组并发、两种更新协议，逐轮执行并汇总。
package run

import (
	"strconv"

	"gosvc/internal/lostwrite/catalog"
	"gosvc/internal/lostwrite/cohort"
	"gosvc/internal/lostwrite/table"
)

// Config 是实验参数。
type Config struct {
	Concurrency []int // 四组并发
	Rounds      int   // 每组并发在每张表上的重复轮次
	Cost        table.Cost
	Seed        int64
}

// DefaultConfig 返回默认实验配置：并发 2/5/10/20，每组 10 轮。
func DefaultConfig() Config {
	return Config{
		Concurrency: []int{2, 5, 10, 20},
		Rounds:      10,
		Cost:        table.DefaultCost(),
		Seed:        20261203,
	}
}

// LatencyStat 是一组事务的端到端延迟统计（微秒）。
type LatencyStat struct {
	P50     int64
	P95     int64
	P99     int64
	Max     int64
	Mean    float64
	Samples int
}

// GroupMetric 是一个 (表,并发,协议) 组合跨全部轮次的指标。
type GroupMetric struct {
	Table       string
	Concurrency int
	Protocol    string
	Rounds      int
	Txns        int
	Committed   int
	Aborted     int
	Conflicts   int
	Retries     int
	Latency     LatencyStat
}

// Experiment 是一次完整实验的产物。
type Experiment struct {
	Cfg     Config
	Ops     []table.Op         // 全量操作日志
	Metrics []GroupMetric      // 延迟与重试指标
	Tables  []catalog.Spec     // 表清单（含必须带版本集合定义）
	Latency map[string][]int64 // 组合键 "表|并发|协议" -> 每事务端到端延迟样本（微秒）
}

// SampleKey 是延迟样本分桶键。
func SampleKey(tbl string, n int, proto string) string {
	return tbl + "|" + strconv.Itoa(n) + "|" + proto
}

// Execute 按配置跑完整实验。
func Execute(cfg Config) *Experiment {
	editable := catalog.EditableTables()
	specs := catalog.All()

	exp := &Experiment{Cfg: cfg, Tables: specs, Latency: map[string][]int64{}}

	// 每张表独立建存储实例；两协议各用一套，避免互相污染日志与版本。
	type target struct {
		spec catalog.Spec
		tb   *table.Table
	}
	newTargets := func(versioned bool) []target {
		var ts []target
		for i, s := range editable {
			seed := cfg.Seed + int64(i)*7919
			tb := table.New(s.Table, versioned, cfg.Cost, seed)
			ts = append(ts, target{s, tb})
		}
		return ts
	}

	noVer := newTargets(false)
	ver := newTargets(true)
	audit := table.New("op_log", false, cfg.Cost, cfg.Seed+99991)

	metric := map[string]*GroupMetric{}
	getMetric := func(tbl string, n int, proto string) *GroupMetric {
		k := SampleKey(tbl, n, proto)
		m, ok := metric[k]
		if !ok {
			m = &GroupMetric{Table: tbl, Concurrency: n, Protocol: proto}
			metric[k] = m
		}
		return m
	}

	allLat := map[string][]int64{}
	addLat := func(tbl string, n int, proto string, xs []int64) {
		k := SampleKey(tbl, n, proto)
		allLat[k] = append(allLat[k], xs...)
	}

	for _, n := range cfg.Concurrency {
		for round := 0; round < cfg.Rounds; round++ {
			// 无版本协议：每轮重置行到版本 0，N 个事务盲写同一行。
			for _, tg := range noVer {
				tg.tb.Reset(cohortRowID, 0)
				r := cohort.Run(tg.tb, cohort.ModeNoVersion, n, round, cfg.Seed)
				collect(tg.tb, &exp.Ops)
				m := getMetric(tg.spec.Table, n, cohort.ModeNoVersion)
				m.Rounds++
				m.Txns += n
				m.Committed += r.Committed
				m.Aborted += r.Aborted
				addLat(tg.spec.Table, n, cohort.ModeNoVersion, r.Latencies())
			}
			// 带版本协议：每轮重置，冲突退避重试直到提交。
			for _, tg := range ver {
				tg.tb.Reset(cohortRowID, 0)
				r := cohort.Run(tg.tb, cohort.ModeVersioned, n, round, cfg.Seed)
				collect(tg.tb, &exp.Ops)
				m := getMetric(tg.spec.Table, n, cohort.ModeVersioned)
				m.Rounds++
				m.Txns += n
				m.Committed += r.Committed
				m.Aborted += r.Aborted
				m.Conflicts += r.Conflicts
				m.Retries += r.Retries
				addLat(tg.spec.Table, n, cohort.ModeVersioned, r.Latencies())
			}
			// 只追加对照：N 个并发 INSERT，无覆盖。
			ar := cohort.RunInsert(audit, n, round)
			m := getMetric(audit.Name, n, "insert")
			m.Rounds++
			m.Txns += n
			m.Committed += ar.Committed
			addLat(audit.Name, n, "insert", ar.Latencies())
		}
	}
	collect(audit, &exp.Ops)

	for k, m := range metric {
		m.Latency = stat(allLat[k])
		exp.Metrics = append(exp.Metrics, *m)
	}
	exp.Latency = allLat
	return exp
}

const cohortRowID = "r1"

func collect(tb *table.Table, dst *[]table.Op) {
	*dst = append(*dst, tb.Log()...)
}
