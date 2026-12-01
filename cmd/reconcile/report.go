package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Report 是一次对账实验的完整记录：参数、矩阵、逐条响应、台账与超时场景。
type Report struct {
	GeneratedAt     time.Time      `json:"generated_at"`
	GoVersion       string         `json:"go_version"`
	Module          string         `json:"module"`
	Config          ConfigSnapshot `json:"config"`
	Cells           []*Cell        `json:"matrix"`
	Requests        []TaggedReq    `json:"requests"`
	Ledger          []LedgerRec    `json:"ledger"`
	Timeout         *TimeoutReport `json:"timeout_scenario"`
	InvariantChecks []string       `json:"invariant_checks"`
	AllPass         bool           `json:"all_invariants_pass"`
}

// verify 对“修复实现”的不变量与缺陷基线的可复现预测做核对，返回检查结论。
func verify(r *Report) []string {
	var checks []string
	add := func(ok bool, msg string) {
		if ok {
			checks = append(checks, "PASS: "+msg)
		} else {
			checks = append(checks, "FAIL: "+msg)
		}
	}
	for _, c := range r.Cells {
		switch c.Impl {
		case implFixed:
			add(c.EmptyResponses == 0,
				fmt.Sprintf("fixed C=%d 空响应=0（实测 %d）", c.Level, c.EmptyResponses))
			add(c.OkResponses == c.Requests,
				fmt.Sprintf("fixed C=%d 全部 %d 个响应均为完整结果（ok=%d other=%d）", c.Level, c.Requests, c.OkResponses, c.OtherResponses))
			add(c.BusinessRuns == c.Rounds,
				fmt.Sprintf("fixed C=%d 业务执行次数=轮数 %d（实测 %d）", c.Level, c.Rounds, c.BusinessRuns))
			add(c.CacheHits == c.Requests-c.Rounds,
				fmt.Sprintf("fixed C=%d 缓存命中数=C-1/轮 合计 %d（实测 %d）", c.Level, c.Requests-c.Rounds, c.CacheHits))
		case implLegacy:
			add(c.EmptyResponses == c.PredictedDefectEmpty,
				fmt.Sprintf("legacy C=%d 空响应复现 R*(C-1)=%d（实测 %d，偏差 %+d）",
					c.Level, c.PredictedDefectEmpty, c.EmptyResponses, c.EmptyVsPrediction))
			add(c.BusinessRuns == c.Rounds,
				fmt.Sprintf("legacy C=%d 业务仍只执行每键 1 次（settle=%d，轮数=%d）", c.Level, c.BusinessRuns, c.Rounds))
		case implSkeleton:
			wantRuns := c.Rounds * c.Level
			add(c.BusinessRuns == wantRuns,
				fmt.Sprintf("skeleton C=%d 无占位导致业务重复执行 R*C=%d（实测 %d，偏差 %+d）",
					c.Level, wantRuns, c.BusinessRuns, c.BusinessDeviation))
			add(c.EmptyResponses == 0,
				fmt.Sprintf("skeleton C=%d 形态为重复执行而非空响应（空响应=%d）", c.Level, c.EmptyResponses))
		}
	}
	checks = append(checks, r.Timeout.Checks...)
	r.InvariantChecks = checks
	r.AllPass = true
	for _, ch := range checks {
		if strings.HasPrefix(ch, "FAIL:") {
			r.AllPass = false
		}
	}
	return checks
}

// writeArtifacts 写 records.json 与 summary.md。
func writeArtifacts(outDir string, r *Report) (string, string, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", "", err
	}
	jsonPath := filepath.Join(outDir, "records.json")
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(jsonPath, raw, 0o644); err != nil {
		return "", "", err
	}
	mdPath := filepath.Join(outDir, "summary.md")
	if err := os.WriteFile(mdPath, []byte(renderMarkdown(r)), 0o644); err != nil {
		return "", "", err
	}
	return jsonPath, mdPath, nil
}

func findCell(r *Report, impl string, level int) *Cell {
	for _, c := range r.Cells {
		if c.Impl == impl && c.Level == level {
			return c
		}
	}
	return nil
}

// renderMarkdown 生成人读对账汇总（数字全部来自实测报告，不手工填写）。
func renderMarkdown(r *Report) string {
	var b strings.Builder
	b.WriteString("# 幂等键三态：四组并发度对账记录\n\n")
	fmt.Fprintf(&b, "- 生成时间：%s（%s）\n", r.GeneratedAt.Format("2006-01-02 15:04:05 MST"), r.GoVersion)
	fmt.Fprintf(&b, "- 并发度分组（四组）：%v；每组 %d 轮，每轮同一键上 C 个请求经屏障同时发起\n", r.Config.Levels, r.Config.Rounds)
	fmt.Fprintf(&b, "- 业务模拟：两步台账（reserve → settle），每步延迟 %dms；成功响应体为 `paid-<key>`\n", r.Config.StepDelayMS)
	fmt.Fprintf(&b, "- 超时参数：占位 PendingTTL=%.0fs（题目取 2 秒）；结果 ResultTTL=%.0fs；缺陷基线 TTL=%.0fs\n\n",
		r.Config.PendingTTLSeconds, r.Config.ResultTTLSeconds, r.Config.BaselineTTLSeconds)

	b.WriteString("## 一、总表：空响应次数与对账偏差\n\n")
	b.WriteString("对账基准：每个键（每轮）业务必须恰好执行 1 次，且 C 个请求都应拿到同一份完整结果，因此**空响应期望为 0、业务执行期望为轮数**。\n\n")
	b.WriteString("| 实现 | 并发度 C | 请求数 | 空响应 | 完整响应 | 缓存命中 | 业务执行(settle) | 空响应偏差 | 业务执行偏差 |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, c := range r.Cells {
		fmt.Fprintf(&b, "| %s | %d | %d | **%d** | %d | %d | %d | **%+d** | %+d |\n",
			implShort(c.Impl), c.Level, c.Requests, c.EmptyResponses, c.OkResponses,
			c.CacheHits, c.BusinessRuns, c.EmptyDeviation, c.BusinessDeviation)
	}
	b.WriteString("\n实现说明：\n\n")
	for _, impl := range []string{implLegacy, implSkeleton, implFixed} {
		b.WriteString("- `" + impl + "`：" + implDesc(impl) + "\n")
	}

	b.WriteString("\n## 二、题目点名示例：缺陷基线在并发度 2 与 16\n\n")
	for _, c := range []int{2, 16} {
		cell := findCell(r, implLegacy, c)
		fmt.Fprintf(&b, "### 并发度 C=%d（每组 %d 轮）\n\n", c, cell.Rounds)
		fmt.Fprintf(&b, "- 每轮 1 个请求赢得锁并插入占位、执行完整业务，拿到真实响应；其余 **C−1=%d** 个请求在业务执行窗口内读到占位行。\n", c-1)
		fmt.Fprintf(&b, "- 占位行携带的是空响应（`Code=0`、`Body` 为空），两态读路径 `键存在即返回 e.resp` 将其当作“有结果”，并错误标记为缓存命中。\n")
		fmt.Fprintf(&b, "- 实测空响应 **%d 次** = %d 轮 × (%d−1)；与对账期望 0 相比，**次数偏差 +%d**（预测偏差 %+d，复现差值 %+d）。\n",
			cell.EmptyResponses, cell.Rounds, c, cell.EmptyDeviation, cell.PredictedDefectEmpty, cell.EmptyVsPrediction)
		fmt.Fprintf(&b, "- 状态归因：被读走的是 **占位（pending）** 状态，被误判为 **有结果（done）**；业务台账中 settle=%d（=轮数 %d，业务只执行一遍），但响应台账多出 %d 条空记录——两份台账不平，对应“第二个请求拿到空响应、业务只完成一半感知”的故障。\n\n",
			cell.BusinessRuns, cell.Rounds, cell.EmptyResponses)
	}

	b.WriteString("## 三、修复后三态实现的四组结果\n\n")
	b.WriteString("| 并发度 C | 空响应 | 完整响应/请求 | 业务执行 | 命中(owner 之外) | 空响应偏差 | 业务偏差 |\n")
	b.WriteString("|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, c := range r.Config.Levels {
		cell := findCell(r, implFixed, c)
		fmt.Fprintf(&b, "| %d | %d | %d/%d | %d | %d | %+d | %+d |\n",
			c, cell.EmptyResponses, cell.OkResponses, cell.Requests, cell.BusinessRuns,
			cell.CacheHits, cell.EmptyDeviation, cell.BusinessDeviation)
	}
	b.WriteString("\n占位请求不再被读走：后来者在 `pending` 上等待 `done` 通道，owner 提交 `done` 后统一收到响应副本；失败或超时则占位回退/过期，由一个等待者重新认领。\n\n")

	b.WriteString("## 四、占位超时 2 秒场景（C 波次：1 个卡死 owner + 2 个占位等待者 + 1 个超时重试）\n\n")
	t := r.Timeout
	b.WriteString("时间线：\n\n| t(ms) | 事件 | 状态 |\n|---:|---|---|\n")
	for _, ev := range t.Timeline {
		fmt.Fprintf(&b, "| %d | %s | `%s` |\n", ev.TMS, ev.Event, ev.State)
	}
	b.WriteString("\n对账核算：\n\n")
	fmt.Fprintf(&b, "- 观测到 P→E 时刻：约 **%d ms**（阈值 %d ms，轮询粒度 5ms）。\n", t.ObservedExpiryMS, t.PendingTTLMS)
	fmt.Fprintf(&b, "- 台账：孤儿第一步（reserve#1）**%d** 条、补偿（compensate）**%d** 条、恢复后完整业务（settle）**%d** 次。\n",
		t.OrphanReserve, t.Compensate, t.FullSettleRuns)
	fmt.Fprintf(&b, "- 恢复波次（2 等待者 + 1 重试）空响应 **%d**；最终键状态 `%s`；卡死旧 owner 放行后因指针 CAS 失权，迟到结果不发布。\n\n",
		t.EmptyWaveResponses, t.FinalState)

	b.WriteString("## 五、自动核对结论\n\n")
	for _, ch := range r.InvariantChecks {
		b.WriteString("- " + ch + "\n")
	}
	fmt.Fprintf(&b, "\n**总体：%s**\n", map[bool]string{true: "全部不变量核对通过", false: "存在 FAIL 项，见上"}[r.AllPass])
	b.WriteString("\n原始逐条响应与台账见 `records.json`。复现：`go run ./cmd/reconcile -out artifacts/reconcile`。\n")
	return b.String()
}

func implShort(impl string) string {
	switch impl {
	case implLegacy:
		return "缺陷B 两态误读"
	case implSkeleton:
		return "缺陷A 无占位(4f9c980)"
	default:
		return "修复 三态状态机"
	}
}
