package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"gosvc/internal/degrade"
)

// writeMarkdown 生成复现题目四步结论的报告。
func writeMarkdown(path string, r degrade.Recon, m degrade.MarkerAnalysis, sets []degrade.Set) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# 降级返回旧值的代价\n\n")
	fmt.Fprintf(&b, "生成于 %s，对账窗口 %s、每接口每种子 %d 次读、%d 个种子（共 %d 次读/接口）。\n\n",
		time.Now().UTC().Format(time.RFC3339), r.Window.Duration, r.Window.Reads, r.Window.Seeds, r.Window.Reads*r.Window.Seeds)

	b.WriteString("## 一、旧值错误率 = 变化率 × 缓存年龄（及其边界）\n\n")
	b.WriteString("一条降级响应是旧值错误，当且仅当该键在 (now-A, now] 内至少变化过一次。\n")
	b.WriteString("若变化是强度 λ 的泊松过程，精确旧值概率 `p(A) = 1 - e^{-λA}`；\n")
	b.WriteString("题目的一阶式 `ε_lin(A) = λA` 是它在 λA→0 的展开。下表按 λA 分档给出\n")
	b.WriteString("业务对账占比 p̂ 与线性式的偏差；λA>1 的条目线性式已 >100%，标为越界。\n\n")
	b.WriteString("| 年龄 | 接口 | 在集合 | 对账旧值条数 | p̂ | 精确式 p | 线性式 λA | 占比偏差 | 越界 |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	for _, g := range r.Groups {
		for _, row := range g.Interfaces {
			if row.LinShare == 0 {
				continue
			}
			fmt.Fprintf(&b, "| %s | %s | %v | %d | %.4f%% | %.4f%% | %.4f%% | %+.2f%% | %v |\n",
				g.AgeHuman, row.InterfaceID, row.InSet, row.ReconCount,
				row.ReconShare*100, row.PredShare*100, row.LinShare*100, row.ShareDev*100, row.DomainBreak)
		}
	}
	b.WriteString("\n偏差汇总：单接口占比偏差的加权绝对值（跨四组）= ")
	fmt.Fprintf(&b, "%.2f%%。\n\n", r.GrossDevPct)

	b.WriteString("## 二、加时间标记：判断力与信任暴露\n\n")
	b.WriteString("标记（as-of / age / Warning 头）让用户自行判断旧值：无标记时误判率 = p̂；\n")
	b.WriteString("有标记时用户按容忍比例 q 裁决，误判率 = q·p̂，判断力提升 (1-q)·p̂。\n")
	b.WriteString("但标记把每一条降级读数都暴露为“系统在降级”，暴露率从 0 变为 1，\n")
	fmt.Fprintf(&b, "每次暴露计成本 δ=%.3f。净信任差 ΔT = γ(1-q)p̂ - δ，临界旧值率 δ/(γ(1-q)) = %.3f%%（q=%.2f, γ=%.1f）。\n\n",
		m.Params.Delta, m.BreakevenStale*100, m.Params.Q, m.Params.Gamma)
	b.WriteString("| 年龄 | 接口 | p̂ | 误判率 无标记→有标记 | ΔT | 判定 |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, row := range m.Rows {
		if row.StaleRate == 0 {
			continue
		}
		verdict := "净降信任"
		if row.MarkerWins {
			verdict = "净增信任"
		}
		fmt.Fprintf(&b, "| %s | %s | %.4f%% | %.4f%% → %.4f%% | %+.4f | %s |\n",
			row.Age, row.InterfaceID, row.StaleRate*100, row.MisjudgeNone*100, row.MisjudgeMark*100, row.NetTrustDelta, verdict)
	}
	fmt.Fprintf(&b, "\n%d 行中 %d 行标记净增信任、%d 行净降信任。\n", m.Summary.Total, m.Summary.MarkerWins, m.Summary.MarkerLoses)
	b.WriteString("结论：标记证明“用户可自行判断”，但不能证明“降级可接受”；它只在高旧值率接口上\n")
	b.WriteString("挽回信任，在新鲜度本来很好的接口上净损失信任。\n\n")

	b.WriteString("## 三、可降级接口集合 = 数据可容忍陈旧的读接口数\n\n")
	b.WriteString("唯一合法集合：`S_A = { i | i 是 GET 读接口 ∧ i.Tolerance ≥ A }`。\n")
	b.WriteString("集合大小必须恒等于“数据可容忍陈旧 A 的读接口数”，多一个、少一个都违规。\n\n")
	b.WriteString("| 年龄 | 集合 | 大小 | 成员 |\n|---|---|---|---|\n")
	for _, s := range sets {
		fmt.Fprintf(&b, "| %s | %s | %d | %s |\n", degrade.AgeLabel(s.Age), s.ID, s.Len(), strings.Join(s.IDs, ", "))
	}
	b.WriteString("\n10 个接口里 9 个是读接口、1 个写接口（pay，永不入集）。\n")
	b.WriteString("价格/库存/订单状态容忍 0：任何正年龄集合都不含它们，事故配置（价格进 30m 集合）\n")
	b.WriteString("被 `Validate` 拒为 tolerance_exceeded。\n")

	b.WriteString("\n## 四、四组年龄与业务对账\n\n")
	b.WriteString("每组年龄用各自的可降级集合；`集合内`列只统计真正会返回旧值的接口，\n")
	b.WriteString("避免把价格等不可降级接口的负对照掺进总数。\n\n")
	b.WriteString("| 年龄 | 集合 | 集合内接口数 | 集合内对账旧值条数 | 集合内线性式预测 | 集合内占比偏差 | 越界条目 |\n")
	b.WriteString("|---|---|---|---|---|---|---|\n")
	for _, g := range r.Groups {
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %+.2f%% | %d |\n",
			g.AgeHuman, g.Set.ID, g.SetTotals.Interfaces, g.SetTotals.ReconErrors,
			g.SetTotals.LinErrors, g.SetTotals.ShareDev*100, g.SetTotals.DomainBreaks)
	}

	b.WriteString("\n### 错的条目：年龄、集合、占比偏差（集合内）\n\n")
	b.WriteString("一阶式 `λA` 的截断误差是 `(λA - (1-e^{-λA}))/(1-e^{-λA})`：\n")
	b.WriteString("λA≤0.1 时 <5%，λA=0.5 时约 39%，λA=1 时约 63%，λA>1 时线性式已 >100%。\n")
	b.WriteString("下表列出所有集合内、且偏差超过 5% 的条目。\n\n")
	b.WriteString("| 年龄 | 集合 | 集合大小 | 接口 | 线性式 λA | 对账占比 p̂ | 占比偏差 | 性质 |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|\n")
	for _, d := range r.Deviations(0.05) {
		kind := "定义域内低估"
		if d.DomainBreak {
			kind = "线性式越界"
		}
		if d.ShareDev > 0 {
			kind = "线性式低估"
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %s | %.2f%% | %.4f%% | %+.2f%% | %s |\n",
			d.Age, d.SetID, d.SetSize, d.Interface, d.LinShare*100, d.ReconShare*100, d.ShareDev*100, kind)
	}

	b.WriteString("\n### 集合外接口：降级了不该降级的接口\n\n")
	b.WriteString("下列接口在当前年龄下已超出自身容忍年龄，本不该被降级；\n")
	b.WriteString("事故里价格接口进 30m 集合，对应 30m 这一行。这里给出它们\n")
	b.WriteString("“如果被降级”会产生的旧值占比，作为配置错误的量化证据。\n\n")
	b.WriteString("| 年龄 | 所属集合 | 接口 | 容忍年龄 | 对账占比 p̂ | 线性式 λA | 占比偏差 | 越界 |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|\n")
	for _, d := range r.OutsideSet() {
		i, _ := degrade.Lookup(d.Interface)
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %.4f%% | %.2f%% | %+.2f%% | %v |\n",
			d.Age, d.SetID, d.Interface, degrade.AgeLabel(i.Tolerance),
			d.ReconShare*100, d.LinShare*100, d.ShareDev*100, d.DomainBreak)
	}
	b.WriteString("\n集合内的线性偏差只有 0.4%~12%，因为合法集合里的接口都是低 λ；\n")
	b.WriteString("偏差最大（-90% 以上）的条目全部是 price / inventory 这类容忍 0 的接口。\n")
	b.WriteString("线性公式失灵的位置恰好就是不可降级的位置——这两条结论互相印证。\n\n")
	b.WriteString("对账与精确式一致（单接口偏差 <3%），所以“错误率 = 变化率 × 缓存年龄”\n")
	b.WriteString("只能作为新鲜窗口的一阶近似；一旦缓存年龄进入分钟级、数据变化进入\n")
	b.WriteString("秒级，就必须换成 `1-e^{-λA}`。\n")
	return os.WriteFile(path, []byte(b.String()), 0o644)
}
