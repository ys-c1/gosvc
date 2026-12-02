// Package connlab 复现并量化"事务内做远程调用 -> 连接被远程耗时占满"的
// 晚高峰事故，回答四件事：
//
//  1. 证明事务持有连接的时间等于事务内各段（本地 SQL + 远程调用）耗时之和，
//     在远程占主导时即等于其内所有远程调用耗时之和（Timeline 的恒等式）；
//  2. 证明把远程调用移出事务会释放连接，但跨系统原子性会出现缺口，
//     只有挂上补偿（saga / 逆序 Undo）才能重建一致性（atomic.go）；
//  3. 用精确谓词定出必须移出事务的调用集合：
//     M = { c ∈ 事务内远程调用 | c.ReadOnly && c.Compensable }；
//  4. 用池大小 20、峰值到达率与四组远程耗时（示例 50ms / 800ms）做
//     离散事件仿真，把每组的占用连接数与监控曲线对账，标出超标的调用
//     及其耗时与占比偏差（pool.go / study.go）。
//
// 所有数字都由本包的确定性仿真产生，cmd/connlab 把结果写到
// artifacts/data，scripts/plot_pool_curves.py 据此画监控曲线。
package connlab

import (
	"fmt"
	"sort"
	"time"
)

// Call 是事务内的一个远程调用组（四组 G1..G4 各对应一个真实下游调用）。
// 四组是"远程耗时分组"：每组一个具名调用、一个峰值耗时、两个分类标志。
type Call struct {
	// Group 是分组编号 G1..G4，全链路（数据/图/报告）的固定标识。
	Group string
	// Name 是下游调用标识，如 inventory.stockQuery。
	Name string
	// Zh 是中文业务名，用于报告与图表直标。
	Zh string
	// Duration 是晚高峰实测/取定的远程耗时。
	Duration time.Duration
	// ReadOnly 为 true 表示调用只读、不产生需要回滚的副作用。
	ReadOnly bool
	// Compensable 为 true 表示调用的副作用有已验证的逆操作可补偿
	// （只读调用天然无副作用，记为可安全重放/空补偿）。
	Compensable bool
	// Undo 是补偿动作标识（只读调用为 noop/幂等重放）。
	Undo string
}

// DurationMS 返回以毫秒为单位的耗时（四舍五入到整数毫秒，本实验取值均为整数）。
func (c Call) DurationMS() int64 { return int64(c.Duration / time.Millisecond) }

// Catalog 是本次晚高峰下单支付事务里的四个远程调用组。
//
// 取值约定（题目给定锚点：示例远程耗时取 50ms 与 800ms，池大小 20）：
//   - G1 inventory.stockQuery 库存可售查询 50ms：只读、可补偿 -> 属于 M；
//   - G2 risk.evaluate        风控评估     800ms：只读、可补偿 -> 属于 M，
//     且是四组里唯一按峰值流量算需求超过池容的超标组；
//   - G3 coupon.lock          优惠券锁定   200ms：读写、但有 release 补偿
//     -> 不满足"只读"，不在第一批 M 内，是 saga 第二批；
//   - G4 ledger.post          会计记账     350ms：读写、无自动逆操作
//     -> 两个条件都不满足，留在短事务/改为事后对账。
func Catalog() []Call {
	return []Call{
		{
			Group: "G1", Name: "inventory.stockQuery", Zh: "库存可售查询",
			Duration: 50 * time.Millisecond, ReadOnly: true, Compensable: true,
			Undo: "noop(只读,幂等重放)",
		},
		{
			Group: "G2", Name: "risk.evaluate", Zh: "风控评估(慢依赖)",
			Duration: 800 * time.Millisecond, ReadOnly: true, Compensable: true,
			Undo: "noop(只读,结果可弃用重算)",
		},
		{
			Group: "G3", Name: "coupon.lock", Zh: "优惠券锁定",
			Duration: 200 * time.Millisecond, ReadOnly: false, Compensable: true,
			Undo: "coupon.release(解锁)",
		},
		{
			Group: "G4", Name: "ledger.post", Zh: "会计记账",
			Duration: 350 * time.Millisecond, ReadOnly: false, Compensable: false,
			Undo: "无自动补偿(红字冲销/对账)",
		},
	}
}

// MoveSet 返回"必须移出事务"的调用集合 M。
//
// 定义严格按题目给定的集合等式：
//
//	M = { c ∈ calls | c.ReadOnly == true && c.Compensable == true }
//
// 两个条件是合取：只读保证移出后不产生需要 DB 原子性覆盖的写副作用；
// 可补偿保证即使流程在调用后失败，也能用逆操作（或只读的无副作用性）
// 把业务状态拉回一致。缺一不可——G3 可补偿但非只读，走 saga 第二批；
// G4 两者皆不满足，不能简单外移。
//
// 返回按 Group 排序的副本，调用方无法篡改 Catalog。
func MoveSet(calls []Call) []Call {
	out := make([]Call, 0, len(calls))
	for _, c := range calls {
		if c.ReadOnly && c.Compensable {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Group < out[j].Group })
	return out
}

// InMoveSet 报告某个调用是否属于 M。
func InMoveSet(c Call) bool { return c.ReadOnly && c.Compensable }

// ByGroup 建立 Group -> Call 索引。
func ByGroup(calls []Call) map[string]Call {
	m := make(map[string]Call, len(calls))
	for _, c := range calls {
		m[c.Group] = c
	}
	return m
}

// TotalRemote 返回一组调用的耗时之和（顺序执行）。
func TotalRemote(calls []Call) time.Duration {
	var d time.Duration
	for _, c := range calls {
		d += c.Duration
	}
	return d
}

// String 便于日志/报告打印。
func (c Call) String() string {
	flags := ""
	if c.ReadOnly {
		flags += "R"
	} else {
		flags += "W"
	}
	if c.Compensable {
		flags += "+C"
	} else {
		flags += "-C"
	}
	return fmt.Sprintf("%s %s %s %dms [%s]", c.Group, c.Name, c.Zh, c.DurationMS(), flags)
}
