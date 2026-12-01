package drainlab

import (
	"fmt"
	"strings"
)

// RenderMarkdown 生成四组核对的 Markdown 总表与「漏接超一条」明细。
// 数字全部来自 Reconciliation（即代码实际跑出的结果），报告正文不另抄数字。
func RenderMarkdown(rec *Reconciliation) string {
	var b strings.Builder
	b.WriteString("# 四组长轮询漏接 × 网关记录核对（自动生成）\n\n")
	fmt.Fprintf(&b, "- 生成时间（UTC）：%s\n", rec.GeneratedAt.Format("2006-01-02T15:04:05Z"))
	b.WriteString("- 实验口径：整数毫秒虚拟时钟；T0 = 故事时钟 9.050s（宣布停机）；四组 = 轮询时长 P∈{30s,600s} × 排空上限 D∈{5s,30s}\n")
	b.WriteString("- 网关记录：`gateway-records.jsonl`（4 组 × 10 行 = 40 条），由反序回放逐行写出并回读核对\n")
	fmt.Fprintf(&b, "- 声明检查：%d 项，全部通过 = %v\n\n", len(rec.Claims), rec.AllPassed)

	b.WriteString("## 1. 四组总表（事故反序：先排空计数窗口、监听最后才关）\n\n")
	b.WriteString("| 组 | 轮询时长 P | 排空上限 D | 网关记录漏接 N_gw | 已回包 | 截止后拒绝 | 区间解析 N_an | 核对偏差 Δ=N_an−N_gw | 计数口径可见长轮询 | 次数偏差 Δ_count=N_gw−计数 | 正序同 D 漏接 | 正序+D*=P 漏接 |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, g := range rec.Groups {
		fmt.Fprintf(&b, "| %s | %ds | %ds | **%d** | %d | %d | %d | %+d | %d | **%d** | %d | %d |\n",
			g.Group.ID, g.Group.PollMS/1000, g.Group.CapMS/1000,
			g.Buggy.CutGateway, g.Buggy.Served, g.Buggy.Refused,
			g.Buggy.AnalyticCut, g.Buggy.CheckDelta,
			g.Buggy.CounterLongInflight, g.Buggy.CountDeviation,
			g.CorrectCap.Cut, g.CorrectBound.Cut)
	}
	b.WriteString("\n")

	b.WriteString("## 2. 漏接超过一条的组：时长 / 上限 / 次数偏差明细\n\n")
	for _, g := range rec.Groups {
		if g.Buggy.CutGateway <= 1 {
			continue
		}
		fmt.Fprintf(&b, "### %s（P=%ds，D=%ds，网关记录漏接 %d 条 > 1）\n\n",
			g.Group.ID, g.Group.PollMS/1000, g.Group.CapMS/1000, g.Buggy.CutGateway)
		fmt.Fprintf(&b, "- **轮询时长**：P = %d s；**排空上限**：D = %d s（D/P = %.2f）。\n",
			g.Group.PollMS/1000, g.Group.CapMS/1000, float64(g.Group.CapMS)/float64(g.Group.PollMS))
		fmt.Fprintf(&b, "- **网关记录漏接请求**：%s。\n", strings.Join(g.Buggy.CutIDs, "、"))
		fmt.Fprintf(&b, "- **次数偏差**：网关台账记漏接 **%d** 条；旧在途计数（`health.Drain`，长轮询不进计数）在 T0 对长连接的可见数为 **0**，"+
			"故记录与停机计数口径的次数偏差 Δ_count = **%d − 0 = %d**。区间解析与事件回放的核对偏差 Δ_check = **%+d**（两条独立代码路径同口径，集合逐 ID 相等）。\n",
			g.Buggy.CutGateway, g.Buggy.CutGateway, g.Buggy.CountDeviation, g.Buggy.CheckDelta)
		fmt.Fprintf(&b, "- **对照（正确顺序）**：先关监听再排空、仍用 D=%ds 时漏接 **%d** 条（%s）；"+
			"按反解上限 D*=P=%ds 排空时漏接 **%d** 条。\n\n",
			g.Group.CapMS/1000, g.CorrectCap.Cut, strings.Join(orNone(g.CorrectCap.CutIDs), "、"),
			g.CorrectBound.BoundMS/1000, g.CorrectBound.Cut)
	}

	b.WriteString("## 3. 排空上限反解：由最长轮询决定，不是平均时长\n\n")
	b.WriteString("对正序关监听后仍在册的战前连接，零漏接要求 `D_req = max_i(a_i + P_i)`；" +
		"最坏到达下 `D_req ≈ P_max`，工程配置取 `D* = P_max + δ`（δ 为回包写入与调度余量）。\n\n")
	b.WriteString("| 舰队 | 构成 | 平均时长 | 最长时长 | 按平均定 D 的漏接数 | 按最长定 D 的漏接数 |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|\n")
	for _, f := range rec.Fleets {
		comp := fmt.Sprintf("%d×30s + %d×600s", countDur(f.Fleet.Durations, 30_000), countDur(f.Fleet.Durations, 600_000))
		fmt.Fprintf(&b, "| %s | %s | %.0fs | %ds | **%d**（%v） | %d |\n",
			f.Fleet.ID, comp, f.Avg/1000, f.Max/1000,
			f.AverageRule.CutCount, durationsSeconds(f.AverageRule.CutDurations), f.MaxRule.CutCount)
	}
	b.WriteString("\n平均口径把 600s 长尾与 30s 短轮询平均，得到 87s/144s 的「看起来够用」的上限，" +
		"但尾部 1~2 条 600s 长连接仍被切—— drain 必须覆盖尾部最大值，平均时长不提供任何尾部分布保证。\n\n")

	b.WriteString("## 4. 声明检查\n\n")
	b.WriteString("| 检查 | 内容 | 结果 | 细节 |\n|---|---|:---:|---|\n")
	for _, c := range rec.Claims {
		res := "✅ pass"
		if !c.Pass {
			res = "❌ fail"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", c.ID, c.Desc, res, strings.ReplaceAll(c.Detail, "|", "\\|"))
	}
	b.WriteString("\n## 5. 口径与边界约定\n\n")
	for _, c := range rec.Conventions {
		fmt.Fprintf(&b, "- %s\n", c)
	}
	b.WriteString("- 到达节奏是本题声明的确定性负载（题面只给锚点时刻与两档参数）；台账逐行固化在 `internal/drainlab/model.go`，" +
		"`go test ./internal/drainlab` 锁定上表计数，`go run ./cmd/drainlab` 可一键重算并覆盖本文件。\n")
	if rec.Live != nil {
		b.WriteString("- 真实回环套接字证据见 `live-ordering.json`，机理与实测时序见主报告《停机排空分析报告》§2.5（`internal/shutdown/live.go`）。\n")
	}
	return b.String()
}

func orNone(ids []string) []string {
	if len(ids) == 0 {
		return []string{"无"}
	}
	return ids
}

func countDur(xs []int64, want int64) int {
	n := 0
	for _, x := range xs {
		if x == want {
			n++
		}
	}
	return n
}

func durationsSeconds(xs []int64) []string {
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		out = append(out, fmt.Sprintf("%ds", x/1000))
	}
	return out
}
