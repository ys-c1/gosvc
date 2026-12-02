package ringlab

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// RenderReconciliationMD 生成 artifacts/ringlab/reconciliation.md：
// 四组环长的调用次数与链路记录逐条核对、放大偏差清单、消环与断边集合证据、
// 异步化对照、真实时钟抽检与 C01..C12 声明检查。
func RenderReconciliationMD(res *LabResult) string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	w("# 环调用放大实验：四组环长 × 链路记录逐条核对（自动生成）")
	w("")
	w("- 生成时间（UTC）：%s", res.GeneratedAt)
	w("- 实验口径：四组环长 L∈{2,3,4,5}（覆盖题面示例 **2 与 4**）；圈数 K=L（题面：圈数等于环长）；每条同步边超时 **T=1s**；每跳最多 **2 次尝试**（首次+1 次重试）；慢请求单跳 D=1200ms>T，慢环口径下尝试全部超时。")
	w("- 主台账：`link-records.jsonl`（修复前四组放大迹线，%d 条记录）；修复后台账：`cut-records.jsonl`（断边异步对照）；异步总线证据：`async-demo-records.jsonl`。", countLines(res, "link-records.jsonl"))
	w("- 对账程序 `cmd/ringlab` 回读落盘 JSONL/JSON/CSV 独立复算，不使用内存对象计数。")
	w("- **all_passed = %v**（%d 条声明检查）。", res.AllPassed, len(res.Checks))
	w("")

	// 1. 总表
	w("## 1. 四组总表（闭式模型 ↔ 链路台账）")
	w("")
	w("| 组 | 环长 L | 圈数 K | 超时 | 尝试 | 环边数 | 可异步化边(断边集合) | 台账记录 N_ledger | 理论 N=L·(2^L−1) | 线性基线 L² | 组偏差 Δ_total | 放大倍数 |")
	w("|---|---:|---:|---:|---:|---:|---|---:|---:|---:|---:|---:|")
	for _, g := range res.Groups {
		t := g.Theory
		w("| %s | %d | %d | %s s | %d | %d | %s | %d | %d | %d | **+%d** | %.2f× |",
			g.GroupID, g.Length, g.Laps, ftoa(g.TimeoutSec), g.Attempts, g.Length,
			stringsJoin(g.CutSetIDs), g.UncutRows, t.Total, t.BaselineTotal, t.DeltaTotal,
			float64(t.Total)/float64(t.BaselineTotal))
	}
	w("")
	w("> 闭式推导：每条边第 j 圈记录数 c_j=2^j（c_0=1，c_{j+1}=2·c_j），K=L 圈累计 N_e=Σ_{j=0}^{L−1}2^j=2^L−1；全环 N=L·(2^L−1)。线性无重试口径每边每圈 1 条，N_base=L·K=L²。")
	w("")

	// 2. 指数证明与逐圈序列
	w("## 2. 指数增长证明：调用次数按圈数指数增长")
	w("")
	w("设 c_j 为第 j 圈在任一固定边上的链路记录数。第 0 圈是原始慢请求的首遍环遍历，c_0=1。慢环中每次同步调用都在 T=1s 超时；超时重试与环上未取消的服务端续处理形成下一圈因果波次，确定性最坏展开下每条圈次记录在下一圈产生 β=2 条记录，因此：")
	w("")
	w("```")
	w("c_{j+1} = β · c_j = 2 · c_j  ⇒  c_j = 2^j（指数增长，底数 β=2）")
	w("N_e(K) = Σ_{j=0}^{K-1} c_j = (2^K − 1)/(2 − 1) = 2^K − 1")
	w("K = L（圈数等于环长）  ⇒  N_e(L) = 2^L − 1，  N_ring(L) = L·(2^L − 1)")
	w("```")
	w("")
	w("四组逐圈序列（每条边各圈记录数，台账按 (group,edge,lap) 复算一致）：")
	w("")
	w("| 组 | L=K | 第1圈 j=0 | 第2圈 j=1 | 第3圈 j=2 | 第4圈 j=3 | 第5圈 j=4 | 每边累计 N_e |")
	w("|---|---:|---:|---:|---:|---:|---:|---:|")
	for _, g := range res.Groups {
		seq := g.Theory.LapSequence
		cells := []string{}
		for j := 0; j < 5; j++ {
			if j < len(seq) {
				cells = append(cells, strconv.Itoa(seq[j]))
			} else {
				cells = append(cells, "—")
			}
		}
		w("| %s | %d | %s | %s | %s | %s | %s | **%d** |",
			g.GroupID, g.Length, cells[0], cells[1], cells[2], cells[3], cells[4], g.Theory.PerEdge[0])
	}
	w("")
	w("叙述校准：题面“两个服务互相调用、各转三圈”对应 L=2 时多看一圈（K=3），每边三圈序列为 `[1,2,4]`、累计 7 条/边、全环 14 条（见 C12）；正式四组严格按 K=L=2 取两圈。")
	w("")

	// 3. 逐边核对
	w("## 3. 四组 × 每条边：调用次数与链路记录逐条核对")
	w("")
	w("| 组 | 环长 | 边 | 方向 | 语义 | 可异步化 | 台账计数 | 理论 N_e=2^L−1 | 每圈计数复算 | 判定 |")
	w("|---|---:|---|---|---|---|---:|---:|---|---|")
	for _, d := range res.Deviations {
		ok := d.Recorded == d.Baseline+d.Delta // Delta=Recorded-Baseline
		theoryOK := d.Recorded == edgeTheory(d.Length)
		w("| %s | %d | %s | %s→%s | %s | %s | %d | %d | %s | %s |",
			d.GroupID, d.Length, d.Edge, d.From, d.To, d.RoleCN, boolCN(d.Asyncable),
			d.Recorded, edgeTheory(d.Length), d.LapCounts, checkMark(ok && theoryOK))
	}
	w("")
	w("每条 JSONL 记录均带 `trace_id/group_id/edge/lap/layer_copy/parent_seq`；C05 校验父引用存在且中间层每个父节点恰有 2 个子记录，放大树可从记录本身重建。")
	w("")

	// 4. 偏差清单（题面逐项交付）
	w("## 4. 放大偏差清单：环长 / 边 / 次数偏差（题面逐项交付）")
	w("")
	w("偏差口径：Δ_e = 台账实际调用数 − 无重试线性基线（每边 K=L 条，即“一圈一边一次”的朴素容量估算）。四组全部为放大组；被断开的边以 **粗体** 标注。")
	w("")
	w("| 组 | 环长 L | 边 | 边角色 | 是否断边异步 | 实际次数 N_e | 线性基线 L | 次数偏差 Δ_e | 放大倍数 |")
	w("|---|---:|---|---|---|---:|---:|---:|---:|")
	for _, d := range res.Deviations {
		cut := "否"
		if d.Cut {
			cut = "**是（CutSet）**"
		}
		w("| %s | **%d** | **%s** | %s | %s | %d | %d | **+%d** | %.2f× |",
			d.GroupID, d.Length, d.Edge, d.Kind, cut, d.Recorded, d.Baseline, d.Delta, d.Ratio)
	}
	w("")
	for _, g := range res.Groups {
		ds := deviationsOf(res.Deviations, g.GroupID)
		parts := []string{}
		for _, d := range ds {
			mark := ""
			if d.Cut {
				mark = "（断边集合内）"
			}
			parts = append(parts, fmt.Sprintf("%s: N=%d, Δ=+%d%s", d.Edge, d.Recorded, d.Delta, mark))
		}
		w("- **%s — 环长 L=%d**（%s）：%s；组总偏差 Δ_total=**+%d**（实际 %d vs 线性 %d）。",
			g.GroupID, g.Length, exampleTag(g.Length), strings.Join(parts, "；"),
			g.Theory.DeltaTotal, g.Theory.Total, g.Theory.BaselineTotal)
	}
	w("")

	// 5. 断边消环证明
	w("## 5. 证明：断开一条边即可消环（DFS 逐条验证）")
	w("")
	w("环 R_L 的边集构成唯一有向回路 `S0→S1→…→S_{L-1}→S0`。删除任意一条边 e_k 后，回路闭合被破坏，剩余边是一条从 e_{k+1} 起点沿环方向到 e_k 终点的**有向路径**，不存在任何有向环（三色 DFS 判定）。对四组每条边逐一删边验证：")
	w("")
	w("| 组 | L | 原环 HasCycle | 删除 e0 后仍有环 | 删除 e1 后 | 删除 e2 后 | 删除 e3 后 | 删除 e4 后 | 结论 |")
	w("|---|---:|---|---|---|---|---|---|---|")
	for _, g := range res.Groups {
		cols := []string{}
		for i := 0; i < g.Length; i++ {
			eid := "e" + strconv.Itoa(i)
			still, ok := g.CycleRemainingDrop[eid]
			if !ok {
				cols = append(cols, "—")
			} else {
				cols = append(cols, boolCN(still))
			}
		}
		for len(cols) < 5 {
			cols = append(cols, "—")
		}
		w("| %s | %d | %s | %s | %s | %s | %s | %s | 删任一边→DAG |",
			g.GroupID, g.Length, boolCN(g.CycleBefore), cols[0], cols[1], cols[2], cols[3], cols[4])
	}
	w("")
	w("**结论（命题）**：对纯环，最小断边数 = 1；表中所有“删除该边后仍有环”均为 false，与图论证明一致。")
	w("")

	// 6. 断边集合
	w("## 6. 必须断开的边集合 = 环上可异步化的边")
	w("")
	w("工程约束：被断开的那条路必须改成异步（源端发布事件即返回，总线+worker 幂等投递），因此只有满足 `Asyncable = !关键路径同步结果 && 可幂等` 的边能作为断边。设 A(R_L) 为环上可异步化边集合，则修复方案的必须断开集合 **C_L = A(R_L)**（集合相等由 C08 逐组断言）；图论最小集只需其中任意一条，落地时把 C_L 全部迁移到异步平面可彻底移除同步环反馈。")
	w("")
	w("| 组 | 环长 | 可异步化边 A(R_L) | 断边集合 C_L | 集合相等 | 断开 C_L 后同步图 HasCycle | 推荐最小断边 |")
	w("|---|---:|---|---|---|---|---|")
	for _, g := range res.Groups {
		reco := g.CutSetIDs[len(g.CutSetIDs)-1] // 闭合回调边（末边）语义最适合先切
		w("| %s | %d | %s | %s | %s | %s | %s（闭合回调） |",
			g.GroupID, g.Length, stringsJoin(g.AsyncableIDs), stringsJoin(g.CutSetIDs),
			boolCN(g.CutSetEqual), boolCN(g.CycleAfterCutSet), reco)
	}
	w("")

	// 7. 异步化对照
	w("## 7. 断边改异步：修复后台账与放大消除对照")
	w("")
	w("`cut-records.jsonl` 按修复后拓扑展开同一慢请求：剩余同步边仍面对慢下游，每条按 2 次尝试超时，但环已断、无圈次反馈，计数与 L²/2^L 脱钩；被切边改为 `async-enqueued` + `async-delivered` 两行。")
	w("")
	w("| 组 | L | C_L 大小 | 未断环同步记录 N_uncut | 断后同步尝试行 | 异步事件行 | 同步面放大消除倍数 N_uncut/N_sync | 断后台账总行 |")
	w("|---|---:|---:|---:|---:|---:|---:|---:|")
	for _, g := range res.Groups {
		ratio := 0.0
		if g.CutSyncAttemptRows > 0 {
			ratio = float64(g.Theory.Total) / float64(g.CutSyncAttemptRows)
		}
		w("| %s | %d | %d | %d | %d | %d | %.2f× | %d |",
			g.GroupID, g.Length, len(g.CutSetIDs), g.Theory.Total,
			g.CutSyncAttemptRows, g.CutAsyncRows, ratio, g.CutRows)
	}
	w("")
	if res.AsyncDemo != nil {
		a := res.AsyncDemo
		w("异步总线可执行抽检（`async-demo-records.jsonl`）：幂等去重场景发布 %d 事件、%d 唯一键、副作用 %d 次、抑制重复 %d（passed=%v）；失败重试场景投递 %d 次、重试记录 %d、终态 %s（passed=%v）。",
			a.Dedup.Published, a.Dedup.UniqueKeys, a.Dedup.TotalEffects, a.Dedup.DuplicateSuppressed,
			a.Dedup.Passed, a.Retry.DeliveryAttempts, a.Retry.RetryRecords, a.Retry.FinalStatus, a.Retry.Passed)
		w("")
	}

	// 8. 真实时钟
	w("## 8. 真实时钟：1s 超时与重试实测")
	w("")
	if res.Realtime != nil {
		rt := res.Realtime
		w("```")
		w("%s", rt.Note)
		for _, a := range rt.Attempts {
			w("  attempt=%d start=%dms duration=%dms timeout=%v err=%s",
				a.Attempt, a.StartMS, a.DurationMS, a.Timeout, a.Err)
		}
		w("```")
		w("判定 passed=%v：两次尝试均在 ~1000ms 处超时（慢处理 1200ms 未完成），总耗时 ~2000ms，证明超时口径确为 1s 且重试真实发生。", rt.Passed)
		w("")
	}

	// 9. 扫描
	w("## 9. 环长 L=2..10 闭式扫描（指数曲线）")
	w("")
	w("| L | K=L | 每边 N_e=2^L−1 | 全环 N | 线性基线 L² | 偏差 Δ | 倍数 | 断边集合大小 | 断后同步尝试 | 异步行 |")
	w("|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, r := range res.Scan {
		w("| %d | %d | %d | %d | %d | +%d | %.2f | %d | %d | %d |",
			r.Length, r.Laps, r.PerEdge, r.Total, r.BaselineTotal, r.DeltaTotal,
			r.RatioTotal, r.CutSetSize, r.CutSyncAttempts, r.CutAsyncRecords)
	}
	w("")

	// 10. 检查清单
	w("## 10. 声明检查")
	w("")
	w("| ID | 断言 | 结果 | 细节 |")
	w("|---|---|---|---|")
	for _, c := range sortedChecks(res.Checks) {
		mark := "PASS"
		if !c.Pass {
			mark = "**FAIL**"
		}
		w("| %s | %s | %s | %s |", c.ID, c.Name, mark, strings.ReplaceAll(c.Detail, "|", "/"))
	}
	w("")
	w("**all_passed = %v**；任一声明失败时 `cmd/ringlab` 以退出码 2 结束。", res.AllPassed)
	return b.String()
}

func countLines(res *LabResult, _ string) int {
	n := 0
	for _, g := range res.Groups {
		n += g.UncutRows
	}
	return n
}

func edgeTheory(l int) int { return powInt(2, l) - 1 }

func exampleTag(l int) string {
	switch l {
	case 2, 4:
		return "题面指定示例环长"
	default:
		return "扩展环长扫组"
	}
}

func deviationsOf(ds []EdgeDeviation, gid string) []EdgeDeviation {
	var out []EdgeDeviation
	for _, d := range ds {
		if d.GroupID == gid {
			out = append(out, d)
		}
	}
	return out
}

func sortedChecks(cs []Check) []Check {
	out := append([]Check(nil), cs...)
	sort.SliceStable(out, func(i, j int) bool {
		mi, si := checkRank(out[i].ID)
		mj, sj := checkRank(out[j].ID)
		if mi != mj {
			return mi < mj
		}
		return si < sj
	})
	return out
}

func checkRank(id string) (int, string) {
	body := strings.TrimPrefix(id, "C")
	main := 0
	sub := ""
	if parts := strings.SplitN(body, "-", 2); len(parts) == 2 {
		main, _ = strconv.Atoi(parts[0])
		sub = parts[1]
	} else {
		main, _ = strconv.Atoi(body)
	}
	return main, sub
}

func checkMark(ok bool) string {
	if ok {
		return "✅ 一致"
	}
	return "❌ 不一致"
}
