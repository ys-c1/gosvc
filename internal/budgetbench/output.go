package budgetbench

import (
	"fmt"
	"os"
	"strings"
)

// writeMarkdown 生成 table.md：报告中所有并列表格的机器生成版本，
// 数字直接来自 records.json 同一批实测，避免手抄偏差。
func writeMarkdown(path string, r Report) error {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	w("# 预算分配实验 · 生成表格\n\n")
	w("> 由 `cmd/budgetbench` 生成于 %s；数据源 `records.json` / `stress-samples.csv` / `worst-case.csv`。\n\n", r.GeneratedAt)

	w("## 0. 实验参数\n\n")
	w("| 参数 | 值 |\n|---|---|\n")
	w("| 层数 n | %d |\n", LayerCount)
	w("| 接口上限 B | %.0f ms |\n", r.CapMS)
	w("| 传播截止调度余量 g | %.0f ms（吸收计时器/调度超调；同压测空链 max≈7.2ms） |\n", r.Config.GuardMS)
	w("| 分配开销预留 δ | %.0f ms |\n", r.Config.ReserveMS)
	w("| 区间可用总额 B−δ | %d ms |\n", r.IntervalCapMS)
	w("| 各层下限 l_i (ms) | %v |\n", intsToStr(r.FloorsMS))
	w("| 压测样本/方案/模式 | %d |\n", r.Config.Requests)
	w("| 并发 worker | %d |\n", r.Config.Workers)
	w("| 随机种子 | %d |\n", r.Config.Seed)
	w("| 慢尾注入概率(每层) | %.2f |\n", r.Config.SlowProb)
	w("| 慢尾工时区间(ms) | %.0f–%.0f |\n", r.Config.SlowMinMS, r.Config.SlowMaxMS)
	w("| 最坏路径每层工时(ms) | %.0f |\n\n", r.Config.WorstWorkMS)

	if r.Overhead != nil {
		w("空链骨架开销（%d 样本，三层计时器/goroutine）：mean=%.3f ms p99=%.3f ms max=%.3f ms。\n\n",
			r.Overhead.N, r.Overhead.MeanMS, r.Overhead.P99MS, r.Overhead.MaxMS)
	}

	w("## 1. 各层正常负载校准（无超时，%d 样本/层）与下限取值\n\n", r.Config.CalibSamples)
	w("| 层 | mean(ms) | p50 | p95 | p99 | max | 计划下限 l_i | p99≤下限 |\n|---|---|---|---|---|---|---|---|\n")
	for _, c := range r.Calibration {
		w("| %s | %.2f | %.2f | %.2f | %.2f | %.2f | %d | %v |\n",
			c.Name, c.MeanMS, c.P50MS, c.P95MS, c.P99MS, c.MaxMS, c.FloorMS, c.Covered)
	}
	w("\n下限取校准 p99 向上留余量后的整数值；δ=25ms 为调度/计时保守预留（实测骨架开销远小于此）。\n\n")

	w("## 2. 各层预算分配区间（耦合可行域）\n\n")
	w("可行域：`a_i ≥ l_i` 且 `Σ a_i ≤ B−δ = %d ms`。第 i 层单独区间 `[l_i, (B−δ) − Σ_{j≠i} l_j]`：\n\n", r.IntervalCapMS)
	w("| 层 | 下限 l_i (ms) | 区间下界 (ms) | 区间上界 (ms) |\n|---|---|---|---|\n")
	for _, row := range r.Intervals {
		w("| %s | %d | %d | %d |\n", row.Layer, row.FloorMS, row.LoMS, row.HiMS)
	}
	w("\n注意：三个区间必须同时满足联合和约束；每层单独落在区间内不代表方案可行（见 S2）。\n\n")

	w("## 3. 四组分配方案与可行性判定\n\n")
	w("| 方案 | 分配 [a1,a2,a3] (ms) | 合计 Σa (ms) | 朴素总预算上界 | 域内可行 | 说明 |\n|---|---|---|---|---|---|\n")
	for _, s := range r.Schemes {
		w("| %s | %s | %d | %d ms (=ΣT_i) | %v | %s |\n",
			s.Name, intsToStr(s.SharesMS), s.SumMS, s.SumMS, s.Feasible, s.Note)
	}
	w("\n")

	w("## 4. 四组方案压测记录 · 朴素独立超时模式（现状复现）\n\n")
	w("同一 seeded 场景脚本、%d 请求、%d 并发；每层超时=该层份额，独立计时不传递剩余预算。\n\n", r.Config.Requests, r.Config.Workers)
	w("| 方案 | 分配(ms) | 合计 | QPS | mean | p50 | p95 | p99 | p999 | max | 超800样本 | 超限率 | 超时层次数 | 慢尾请求数 |\n")
	w("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, st := range r.Stress {
		if st.Mode != "naive-independent" {
			continue
		}
		w("| %s | %s | %d | %.0f | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f | %d | %.2f%% | %d | %d |\n",
			st.Scheme, intsToStr(st.SharesMS), st.SumMS, st.QPS, st.MeanMS, st.P50MS, st.P95MS, st.P99MS, st.P999MS, st.MaxMS,
			st.OverCapN, st.OverCapPct, st.TimeoutStages, st.SlowRequests)
	}
	w("\n偏差口径：偏差 = 实测分位/最大值 − 800ms；详见报告正文超限标注。\n\n")

	w("## 5. 同四方案 · 剩余预算传播模式（修复对照）\n\n")
	w("每条请求一个共享预算 B−g=%.0fms（g=%.0fms 调度余量）；第 i 层授予 `G_i = min(a_i, Remaining)`。\n\n", r.CapMS-r.Config.GuardMS, r.Config.GuardMS)
	w("| 方案 | 分配(ms) | 合计 | QPS | mean | p50 | p95 | p99 | p999 | max | 超800样本 | 超限率 | 超时层次数 |\n")
	w("|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, st := range r.Stress {
		if st.Mode != "propagated-remaining" {
			continue
		}
		w("| %s | %s | %d | %.0f | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f | %d | %.2f%% | %d |\n",
			st.Scheme, intsToStr(st.SharesMS), st.SumMS, st.QPS, st.MeanMS, st.P50MS, st.P95MS, st.P99MS, st.P999MS, st.MaxMS,
			st.OverCapN, st.OverCapPct, st.TimeoutStages)
	}
	w("\n")

	w("## 6. 最坏路径实测（每层真实工时 %.0f ms > 所有授予，%d 样本/格，%d 并发）\n\n", r.Config.WorstWorkMS, r.Config.WorstN, r.Config.Workers)
	w("| 方案 | 模式 | QPS | mean(ms) | p50 | p95 | max | 超800样本 |\n|---|---|---|---|---|---|---|---|\n")
	for _, st := range r.Worst {
		w("| %s | %s | %.0f | %.1f | %.1f | %.1f | %.1f | %d/%d |\n",
			st.Scheme, st.Mode, st.QPS, st.MeanMS, st.P50MS, st.P95MS, st.MaxMS, st.OverCapN, st.N)
	}
	w("\n")

	w("## 7. 确定性核算证明（budget.ModelChain，输入工作 %s ms/层，理论 B=%.0fms）\n\n", fmt.Sprintf("%.0f", r.Config.WorstWorkMS), r.CapMS)
	w("| 方案 | 模式 | 核算总时长(ms) | 各层授予 G_i | 各层占用 d_i | 层超时 | 预算钳制 | 超 B |\n|---|---|---|---|---|---|---|---|\n")
	for _, p := range r.ModelProof {
		w("| %s | %s | %.0f | %s | %s | %v | %v | %v |\n",
			p.Scheme, p.Mode, p.TotalMS, intsToStr(p.GrantedMS), intsToStr(p.OccupiedMS),
			boolStr(p.Timeout), p.BudgetHit, p.OverCap)
	}
	w("\n")

	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return nil
}

func boolStr(xs []bool) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		if x {
			parts[i] = "T"
		} else {
			parts[i] = "F"
		}
	}
	return "[" + strings.Join(parts, ",") + "]"
}
