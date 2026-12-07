package audit

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// DemandBucket 是一个合规查询需求桶：针对某类记录、某记录年龄（天）的
// 查询权重。权重之和即合规查询总量；用于核对“可查率”。
type DemandBucket struct {
	Kind    Kind
	AgeDays float64
	Weight  float64
}

// DefaultDemand 还原题述的查询年龄/类型分布（权重合计 100）：
//   - 90 天内的近期合规查询占 70（现状 90 天窗口可覆盖）；
//   - 91~730 天的历史合规查询占 30（现状硬删后不可查）——即“不可查占比三成”；
//   - 历史查询以安全/资金类为主（15+12），普通操作类仅 3。
func DefaultDemand() []DemandBucket {
	return []DemandBucket{
		// 近期（<=90 天）合计 70
		{Kind: KindOperation, AgeDays: 25, Weight: 18},
		{Kind: KindOperation, AgeDays: 80, Weight: 10},
		{Kind: KindFinancial, AgeDays: 15, Weight: 16},
		{Kind: KindFinancial, AgeDays: 85, Weight: 9},
		{Kind: KindSecurity, AgeDays: 10, Weight: 12},
		{Kind: KindSecurity, AgeDays: 88, Weight: 5},
		// 历史（91~730 天）合计 30
		{Kind: KindSecurity, AgeDays: 200, Weight: 8},
		{Kind: KindSecurity, AgeDays: 420, Weight: 6},
		{Kind: KindSecurity, AgeDays: 700, Weight: 1},
		{Kind: KindFinancial, AgeDays: 160, Weight: 5},
		{Kind: KindFinancial, AgeDays: 500, Weight: 5},
		{Kind: KindFinancial, AgeDays: 720, Weight: 2},
		{Kind: KindOperation, AgeDays: 120, Weight: 1},
		{Kind: KindOperation, AgeDays: 400, Weight: 2},
	}
}

// CostParams 是存储成本测算参数（规划假设，可按真实流量/报价替换）。
type CostParams struct {
	EventsPerDay  float64 // 日审计事件量
	AvgBytes      float64 // 单条事件平均原始字节（JSON）
	HotPriceGBMo  float64 // 热存单价 ¥/GB·月（主库/SSD + 索引膨胀前的存储报价口径）
	ColdPriceGBMo float64 // 冷存单价 ¥/GB·月（对象存储/压缩段）
	ArchPriceGBMo float64 // 归档单价 ¥/GB·月（归档存储/WORM 导出包）
	Compression   float64 // 压缩比 = 原始字节 / 落盘字节（JSON 日志经验 4 左右）
	HotOverhead   float64 // 热存行+索引膨胀系数
}

// DefaultCostParams 取中等规模假设：10 万条/日 × 1.5KB ≈ 150MB/日原始量；
// 单价取国内云常见量级（热存 ¥0.8/GB·月、冷对象 ¥0.12、归档 ¥0.04）。
func DefaultCostParams() CostParams {
	return CostParams{
		EventsPerDay:  100_000,
		AvgBytes:      1500,
		HotPriceGBMo:  0.80,
		ColdPriceGBMo: 0.12,
		ArchPriceGBMo: 0.04,
		Compression:   4.0,
		HotOverhead:   1.5,
	}
}

// ClassVolume 是记录类型的流量占比（按条数）。
type ClassVolume struct {
	Kind  Kind
	Share float64
}

// DefaultMix 流量结构：普通操作日志 70%，资金 20%，安全 10%。
func DefaultMix() []ClassVolume {
	return []ClassVolume{
		{KindOperation, 0.70},
		{KindFinancial, 0.20},
		{KindSecurity, 0.10},
	}
}

// ScenarioResult 是一个保留方案的可查率与稳态存储成本核算结果。
type ScenarioResult struct {
	Name           string
	Policy         PolicySet
	TotalDemand    float64
	OnlineQuery    float64 // 热+冷时间范围检索可覆盖的需求权重占比
	ArchiveQuery   float64 // 含到期导出归档（在 ArchiveKeep 内）的可覆盖占比
	HotGB          float64
	ColdGB         float64
	ArchiveGB      float64
	MonthlyCostCNY float64
	AnnualCostCNY  float64
}

// Evaluate 核算一个方案。口径：
//   - 可查率：需求桶目标记录年龄 <= 该类 Retention 即在线可查；
//     若策略要求导出且年龄 <= Retention+ArchiveKeep，归档亦可取；
//   - 稳态容量（Little 定律）：各层 GB = 日原始 GB × 占比 × 停留天数，
//     热存乘膨胀系数、冷/归档除压缩比。
func Evaluate(name string, p PolicySet, demand []DemandBucket, cp CostParams, mix []ClassVolume) ScenarioResult {
	res := ScenarioResult{Name: name, Policy: p}
	rawDayGB := cp.EventsPerDay * cp.AvgBytes / 1e9

	for _, b := range demand {
		res.TotalDemand += b.Weight
		tier, err := p.TierFor(b.Kind)
		if err != nil {
			continue
		}
		age := time.Duration(b.AgeDays * float64(Day))
		online := age <= tier.Retention
		if online {
			res.OnlineQuery += b.Weight
			res.ArchiveQuery += b.Weight
			continue
		}
		// 超出在线保留期的记录：只有“到期前导出且归档包仍在 ArchiveKeep 窗口内”
		// 时，才能经归档取证取回。
		if tier.Export && tier.ArchiveKeep > 0 && age <= tier.Retention+tier.ArchiveKeep {
			res.ArchiveQuery += b.Weight
		}
	}
	if res.TotalDemand > 0 {
		res.OnlineQuery /= res.TotalDemand
		res.ArchiveQuery /= res.TotalDemand
	}

	for _, m := range mix {
		tier, err := p.TierFor(m.Kind)
		if err != nil {
			continue
		}
		hotDays := float64(tier.HotTTL / Day)
		coldDays := math.Max(0, float64(tier.Retention-tier.HotTTL)/float64(Day))
		res.HotGB += rawDayGB * m.Share * hotDays * cp.HotOverhead
		res.ColdGB += rawDayGB * m.Share * coldDays / cp.Compression
		if tier.Export && tier.ArchiveKeep > 0 {
			res.ArchiveGB += rawDayGB * m.Share * float64(tier.ArchiveKeep/Day) / cp.Compression
		}
	}
	res.MonthlyCostCNY = res.HotGB*cp.HotPriceGBMo +
		res.ColdGB*cp.ColdPriceGBMo +
		res.ArchiveGB*cp.ArchPriceGBMo
	res.AnnualCostCNY = res.MonthlyCostCNY * 12
	return res
}

// ReferenceScenarios 返回题述两版 + 一刀切对照版的核算结果。
func ReferenceScenarios(cp CostParams) []ScenarioResult {
	d := DefaultDemand()
	mix := DefaultMix()
	return []ScenarioResult{
		Evaluate("P0 按成本：统一90天硬删", CostDrivenPolicy(), d, cp, mix),
		Evaluate("P1 按合规一刀切：全部24个月", UniformCompliancePolicy(), d, cp, mix),
		Evaluate("P2 按合规分级（推荐）", ComplianceTieredPolicy(), d, cp, mix),
	}
}

// FormatTable 把核算结果渲染成 Markdown 表格（供测试日志与文档复用）。
func FormatTable(rs []ScenarioResult) string {
	var b strings.Builder
	b.WriteString("| 方案 | 在线可查率 | 含归档可查率 | 热存GB | 冷存GB | 归档GB | 月成本¥ | 年成本¥ |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, r := range rs {
		fmt.Fprintf(&b, "| %s | %.1f%% | %.1f%% | %.2f | %.2f | %.2f | %.2f | %.2f |\n",
			r.Name, r.OnlineQuery*100, r.ArchiveQuery*100,
			r.HotGB, r.ColdGB, r.ArchiveGB, r.MonthlyCostCNY, r.AnnualCostCNY)
	}
	return b.String()
}
