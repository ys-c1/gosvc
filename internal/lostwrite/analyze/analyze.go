// Package analyze 只依据操作日志独立重算丢写与重合次数，不信任存储层自报的 Lost 标记。
//
// 核对方法（可人工复算）：
//  1. 把 read 日志按 (表,并发,轮次,事务,尝试) 建索引，取出每次更新所基于的读版本 rv；
//  2. 同一 (表,并发,轮次,协议) 内的已提交 update 按存储提交序号 Seq 排序，第 k 次提交
//     （k 从 0 起）写入前行版本恰为 k；
//  3. 陈旧读（重合）判定：rv < k —— 该事务读到的版本在它提交前已被他人推进；
//  4. 不带版本协议下陈旧读必然盲写成功并覆盖他人成果，故 丢写数 == 重合数；
//  5. 带版本协议下陈旧写在 WHERE version=? 处冲突、不会提交，重合全部转化为可计数的重试。
package analyze

import (
	"fmt"
	"sort"

	"gosvc/internal/lostwrite/table"
)

// GroupKey 标识一组同表、同并发、同协议、同轮次的操作。
type GroupKey struct {
	Table       string
	Concurrency int
	Protocol    string
	Round       int
}

// GroupReport 是一组操作的日志核对结果。
type GroupReport struct {
	Key GroupKey
	// 日志直接计数
	Reads       int
	Commits     int
	Conflicts   int
	FlaggedLost int // 存储层自报的 Lost=true 条数
	// 独立重算
	Overlap        int // 陈旧读次数（并发更新重合次数）
	Lost           int // 由日志重算的丢写次数（无版本协议）
	BlockedOverlap int // 被版本谓词拦截的陈旧重合次数（带版本协议，由 conflict 日志重算）
	// 偏差
	LostOverlapDiff int // 丢写数 - 重合数，无版本协议下必须为 0
}

// key 把 read 日志与 update 日志连接起来。维度必须与 GroupKey 对齐：
// 同名表在不同协议、并发度、轮次下各有独立日志，缺任一字段都会跨组覆盖读版本。
type readRef struct {
	table       string
	concurrency int
	round       int
	protocol    string
	txn         int
	attempt     int
}

// Run 对全量操作日志分组核对。
func Run(ops []table.Op) map[GroupKey]*GroupReport {
	readVersion := map[readRef]int64{}
	groups := map[GroupKey]*GroupReport{}

	get := func(k GroupKey) *GroupReport {
		g, ok := groups[k]
		if !ok {
			g = &GroupReport{Key: k}
			groups[k] = g
		}
		return g
	}

	for _, op := range ops {
		k := GroupKey{op.Table, op.Concurrency, op.Protocol, op.Round}
		g := get(k)
		switch op.OpType {
		case "read":
			g.Reads++
			readVersion[readRef{op.Table, op.Concurrency, op.Round, op.Protocol, op.TxnID, op.Attempt}] = op.BaseVersion
		case "insert":
			g.Commits++ // 只追加：每次插入都是新行，不存在覆盖
		case "update":
			if op.Outcome == "conflict" {
				g.Conflicts++
				continue
			}
			if op.Outcome != "committed" {
				continue
			}
			g.Commits++
			if op.Lost {
				g.FlaggedLost++
			}
		}
	}

	// 独立重算：每个组内按 Seq 排序已提交更新，连接读版本后判定陈旧读。
	for _, g := range groups {
		var commits []table.Op
		var conflicts []table.Op
		for _, op := range ops {
			if op.OpType != "update" {
				continue
			}
			if (GroupKey{op.Table, op.Concurrency, op.Protocol, op.Round}) != g.Key {
				continue
			}
			switch op.Outcome {
			case "committed":
				commits = append(commits, op)
			case "conflict":
				conflicts = append(conflicts, op)
			}
		}
		sort.Slice(commits, func(i, j int) bool { return commits[i].Seq < commits[j].Seq })

		for ordinal, op := range commits {
			rv, ok := readVersion[readRef{op.Table, op.Concurrency, op.Round, op.Protocol, op.TxnID, op.Attempt}]
			if !ok {
				continue
			}
			// 行初始版本为 0，第 ordinal 次提交前的行版本就是 ordinal。
			if rv < int64(ordinal) {
				g.Overlap++ // 读到旧值：与已提交的他人更新重合
				// 无版本谓词时陈旧写照常提交 → 丢写；带版本谓词时陈旧写根本到不了这里。
				if g.Key.Protocol == "no_version" {
					g.Lost++
				}
			}
		}

		// 带版本协议：冲突记录携带的 BaseVersion 必须能连接到同事务同尝试的读日志。
		// 存储层只在行当前版本 > 读版本时返回冲突（版本只增不减），
		// 因而每条连接成功的冲突都是一次被版本谓词拦截的陈旧重合。
		for _, op := range conflicts {
			if _, ok := readVersion[readRef{op.Table, op.Concurrency, op.Round, op.Protocol, op.TxnID, op.Attempt}]; ok {
				g.BlockedOverlap++
			}
		}
		g.LostOverlapDiff = g.Lost - g.Overlap
	}
	return groups
}

// Aggregate 把同 (表,并发,协议) 的多轮结果加总。
type AggKey struct {
	Table       string
	Concurrency int
	Protocol    string
}

// AggReport 是跨轮次加总与理论偏差。
type AggReport struct {
	Agg            AggKey
	Rounds         int
	Txns           int
	Commits        int
	Conflicts      int
	Overlap        int
	BlockedOverlap int
	Lost           int
	FlaggedLost    int
	// 无版本协议的理论丢写：每轮 N 个事务读同一旧版本，N-1 个被覆盖。
	ExpectedLost int
	// 实测丢写与理论值的偏差、以及自报标记与重算值的偏差。
	MeasuredVsExpected int
	FlagVsRecomputed   int
}

// Aggregate 汇总分组报告。txnsPerRound 提供每组的事务数（并发度）。
func Aggregate(groups map[GroupKey]*GroupReport) []AggReport {
	acc := map[AggKey]*AggReport{}
	for _, g := range groups {
		k := AggKey{g.Key.Table, g.Key.Concurrency, g.Key.Protocol}
		a, ok := acc[k]
		if !ok {
			a = &AggReport{Agg: k}
			acc[k] = a
		}
		a.Rounds++
		a.Commits += g.Commits
		a.Conflicts += g.Conflicts
		a.Overlap += g.Overlap
		a.BlockedOverlap += g.BlockedOverlap
		a.Lost += g.Lost
		a.FlaggedLost += g.FlaggedLost
	}
	out := make([]AggReport, 0, len(acc))
	for _, a := range acc {
		a.Txns = a.Rounds * a.Agg.Concurrency
		if a.Agg.Protocol == "no_version" {
			a.ExpectedLost = a.Rounds * (a.Agg.Concurrency - 1)
		}
		a.MeasuredVsExpected = a.Lost - a.ExpectedLost
		a.FlagVsRecomputed = a.FlaggedLost - a.Lost
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Agg.Table != out[j].Agg.Table {
			return out[i].Agg.Table < out[j].Agg.Table
		}
		if out[i].Agg.Concurrency != out[j].Agg.Concurrency {
			return out[i].Agg.Concurrency < out[j].Agg.Concurrency
		}
		return out[i].Agg.Protocol < out[j].Agg.Protocol
	})
	return out
}

// Percentile 用最近秩法取百分位（p 取 0..1），输入微秒。
func Percentile(xs []int64, p float64) int64 {
	if len(xs) == 0 {
		return 0
	}
	cp := append([]int64(nil), xs...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	rank := int(p*float64(len(cp)-1)) + 1
	if rank < 1 {
		rank = 1
	}
	if rank > len(cp) {
		rank = len(cp)
	}
	return cp[rank-1]
}

// Check 对核对结果做断言式检查，返回所有不满足预期的问题，空切片表示全部通过。
func Check(aggs []AggReport) []string {
	var problems []string
	for _, a := range aggs {
		switch a.Agg.Protocol {
		case "no_version":
			if a.MeasuredVsExpected != 0 {
				problems = append(problems, fmt.Sprintf(
					"表 %s 并发 %d：无版本丢写实测 %d 与理论 %d 偏差 %d",
					a.Agg.Table, a.Agg.Concurrency, a.Lost, a.ExpectedLost, a.MeasuredVsExpected))
			}
			if a.FlagVsRecomputed != 0 {
				problems = append(problems, fmt.Sprintf(
					"表 %s 并发 %d：存储自报丢写 %d 与日志重算 %d 偏差 %d",
					a.Agg.Table, a.Agg.Concurrency, a.FlaggedLost, a.Lost, a.FlagVsRecomputed))
			}
		case "versioned":
			if a.Lost != 0 {
				problems = append(problems, fmt.Sprintf(
					"表 %s 并发 %d：带版本协议出现 %d 次丢写，应为 0", a.Agg.Table, a.Agg.Concurrency, a.Lost))
			}
			// 守恒：每次冲突都必须能被日志独立重算为一次被拦截的陈旧重合。
			if a.BlockedOverlap != a.Conflicts {
				problems = append(problems, fmt.Sprintf(
					"表 %s 并发 %d：冲突 %d 与重算的被拦截重合 %d 不一致",
					a.Agg.Table, a.Agg.Concurrency, a.Conflicts, a.BlockedOverlap))
			}
		case "insert":
			if a.Lost != 0 || a.Overlap != 0 {
				problems = append(problems, fmt.Sprintf(
					"只追加表 %s：出现丢写 %d 重合 %d，应恒为 0", a.Agg.Table, a.Lost, a.Overlap))
			}
		}
	}
	return problems
}
