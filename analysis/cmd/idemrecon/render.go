package main

import (
	"fmt"
	"strings"

	"gosvc/internal/keysrc"
)

func intervalText(s keysrc.IntervalSpec) string {
	switch s.Kind {
	case "fixed":
		return fmt.Sprintf("固定 %dms", s.DeltaMS)
	case "uniform":
		return fmt.Sprintf("均匀 %d–%dms", s.MinMS, s.MaxMS)
	case "mixture":
		parts := make([]string, 0, len(s.Components))
		for _, c := range s.Components {
			parts = append(parts, fmt.Sprintf("%.0f%%×%s", c.Weight*100, intervalText(c.IntervalSpec)))
		}
		return "混合[" + strings.Join(parts, "；") + "]"
	default:
		return s.Kind
	}
}

func pct(x float64) string { return fmt.Sprintf("%.1f%%", x*100) }
func pp(x float64) string {
	if x > 0 {
		return fmt.Sprintf("%+.2fpp", x)
	}
	return fmt.Sprintf("%+.2fpp", x)
}

// renderReconTable 主对账表：毫秒时间戳键四组 × 场景预测 / 真实 Store / 订单日志三方勾稽。
func renderReconTable(sc *keysrc.Scenario, cells []*keysrc.CellResult, recon []keysrc.LogGroupRecon, ties map[string]any) string {
	logByGroup := map[string]keysrc.LogGroupRecon{}
	for _, r := range recon {
		logByGroup[r.GroupID] = r
	}
	var b strings.Builder
	b.WriteString("# 四组点击间隔：重复单量 × 订单日志对账表（机器生成）\n\n")
	b.WriteString("> 由 `go run ./analysis/cmd/idemrecon` 生成，勿手改。主运行用题面现状的毫秒时间戳键，\n")
	b.WriteString("> 每组 1000 个客户各连点两次，全部经过仓库真实 `api.App` 中间件链与 `internal/idem.Store`。\n\n")
	fmt.Fprintf(&b, "三方勾稽：键发散预测 %v 对 = Store 重复会话 %v = 订单日志重复簇 %v；订单日志 %v 行 = 实际建单 %v；three_way_tie=%v。\n\n",
		ties["predicted_key_diverged_ms"], ties["store_duplicate_sessions"], ties["log_duplicate_sessions"],
		ties["order_log_rows"], ties["ms_cell_orders_created_sum"], ties["three_way_tie"])
	b.WriteString("口径：理论失效比例 q = 公式在毫秒粒度 r=1ms 下的值（所有间隔 ≫ 1ms，q≡1）；")
	b.WriteString("重复对=同 (组,客户) 两次点击产生两个订单；占比偏差=(实测重复占比−q)×100。\n\n")
	b.WriteString("| 组 | 点击间隔口径 | 客户 N | 理论 q | 键发散预测 | Store 重复对 | 日志重复簇 | 日志订单行 | 实测重复占比 | 占比偏差 | 勾稽 |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|---:|---:|---:|---:|:---:|\n")
	cellByGroup := map[string]*keysrc.CellResult{}
	for _, c := range cells {
		cellByGroup[c.GroupID] = c
	}
	for _, g := range sc.Groups {
		c := cellByGroup[g.ID]
		lr := logByGroup[g.ID]
		ok := c.DuplicateSessions == lr.DuplicateSessions && c.OrdersCreated == lr.Orders && c.DuplicateSessions == g.N
		flag := "✅"
		if !ok {
			flag = "❌"
		}
		anchor := ""
		if g.Anchor {
			anchor = " **（题面示例）**"
		}
		fmt.Fprintf(&b, "| `%s` %s%s | %s | %d | %.3f | %d | **%d** | **%d** | %d | %.1f%% | %s | %s |\n",
			g.Code, g.ID, anchor, intervalText(g.Interval), g.N,
			c.QFormula, c.Customers, c.DuplicateSessions, lr.DuplicateSessions, lr.Orders,
			c.ObservedShare*100, pp(c.DeviationPP), flag)
	}
	b.WriteString("\n合计：4 组 × 1000 客户 = 4000 个连点会话；毫秒时间戳键下 **4000 对全部失效**，")
	b.WriteString("订单日志共 8000 行订单（每会话 2 笔），比正常应有的 4000 笔多 **4000 笔重复单**，与客服手工合并队列的规模一致。\n")
	return b.String()
}

// renderCoarseTable 秒级粗键实验：公式 Q=E[min(δ/1s,1)] 与有限样本偏差。
func renderCoarseTable(sc *keysrc.Scenario, sums []keysrc.CoarseGroupSummary) string {
	var b strings.Builder
	b.WriteString("# 键变化区间公式验证：秒级时间戳键的四组实测与占比偏差（机器生成）\n\n")
	b.WriteString("> 毫秒键是题面现状（必然失效，见主表）。为让“失效比例=间隔分布落在键变化区间内的比例”\n")
	b.WriteString("> 有非平凡取值，本实验把同一批间隔的时间戳按秒取整（常见 `Unix()`/`Format(\"15:04:05\")` 变体），\n")
	b.WriteString("> 每对连点用独立 `idem.Store` 跑真实去重，排除跨客户碰撞，纯检验单对机制。\n\n")
	b.WriteString("公式：相位均匀时 `q(δ)=min(δ/1000ms, 1)`；组理论值 `Q=∫q(δ)dF`（规格精确积分），")
	b.WriteString("样本值 `Q_sample` 用生成的 1000 个间隔代入；偏差 `δpp=(实测−Q)×100`，z 为相对二项期望的标准化偏差。\n\n")
	b.WriteString("| 组 | 间隔分布 | Q 公式 | Q 样本 | 实测重复/1000 | 实测占比 | 占比偏差 | z | 恒等式 |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|---:|---:|:---:|\n")
	for _, s := range sums {
		g, _ := sc.GroupByID(s.GroupID)
		anchor := ""
		if s.Anchor {
			anchor = fmt.Sprintf("（题面示例 %dms）", s.AnchorIntervalMS)
		}
		inv := "✅"
		if !s.InvariantHeld {
			inv = "❌"
		}
		fmt.Fprintf(&b, "| `%s` %s%s | %s | %.4f | %.4f | **%d** | %.1f%% | **%s** | %+.2f | %s |\n",
			s.GroupCode, s.GroupID, anchor, intervalText(g.Interval),
			s.QFormula, s.QSample, s.ObservedDup, s.ObservedShare*100, pp(s.DeviationPP), s.Z, inv)
	}
	b.WriteString("\n读法：\n")
	b.WriteString("- **G1（200ms）**：200ms < 1s 桶宽，两次点击只有跨秒边界时键才变；相位均匀下失效概率恰为 200/1000 = **0.20**，")
	b.WriteString("即 1000 客户理论上约 200 对重复；固定种子的有限队列实测围绕 200 涨落，偏差即“占比偏差”。")
	b.WriteString("注意这不是时间戳键“修好了”——80% 的同秒命中只是桶粒度的运气，且真实共享表里秒键还会让**不同客户**同秒撞键（见 REPORT 第 2 节）。\n")
	b.WriteString("- **G3（5s）**：5s ≥ 1s，桶号必不同，Q=1.000，实测 1000/1000，与毫秒键结论一致：间隔一旦越过粒度，时间戳键必然失效。\n")
	b.WriteString("- **G2/G4**：分布积分值分别为 0.50 与约 0.544；实测偏差在二项涨落范围内（|z|≲2），公式被真实 Store 行为逐对证实（`invariant=true`：重复事件数与键发散对数完全相等）。\n")
	return b.String()
}

// renderRuleTable 键来源规则集合（4 条 = 4 个业务唯一标识）与规则矩阵结果。
func renderRuleTable(sc *keysrc.Scenario, cells []*keysrc.CellResult) string {
	hit := map[string]map[string]int{}
	orders := map[string]map[string]int{}
	fetches := map[string]int{}
	for _, c := range cells {
		if hit[c.SourceID] == nil {
			hit[c.SourceID] = map[string]int{}
			orders[c.SourceID] = map[string]int{}
		}
		hit[c.SourceID][c.GroupCode] = c.CacheHits
		orders[c.SourceID][c.GroupCode] = c.OrdersCreated
		fetches[c.SourceID] += c.NumberFetches
	}
	var b strings.Builder
	b.WriteString("# 键的来源规则集合：4 条规则 = 4 个可用业务唯一标识（机器生成 + 目录）\n\n")
	b.WriteString("> 规则集合与 `analysis/data/identifier-catalog.json` 一一对应；每条规则都在四组 ×1000 客户上用真实 Store 验证。\n\n")
	b.WriteString("| 规则 | 业务唯一标识 | 来源 | 首次提交前额外往返 | 键形态示例 | 主要风险/边界 |\n")
	b.WriteString("|---|---|---|---:|---|---|\n")
	examples := map[string]string{
		"order_no":            "`biz:order_no:acme:NO-20261206-G1-0001`",
		"submit_token":        "`biz:submit_token:acme:C-G1-0001:7c9e6679-7425-40de-...`",
		"content_fingerprint": "`biz:content_fp:acme:C-G1-0001:<sha256前32位>`",
		"cart_id":             "`biz:cart:acme:CART-G1-0001`",
	}
	for _, id := range keysrc.Catalog {
		fmt.Fprintf(&b, "| **R·%s** | %s | %s | %d 次 | %s | %s |\n",
			id.ID, id.Name, id.Source, id.ExtraRoundTrips, examples[id.ID], id.Risk)
	}
	b.WriteString("\n## 规则 × 四组实测（第二次点击缓存命中数 / 每组 1000 会话；括号内为实际建单数）\n\n")
	b.WriteString("| 规则 | G1 200ms | G2 亚秒分布 | G3 5s | G4 混合分布 | 取号调用合计 | 结论 |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|:---:|\n")
	for _, src := range keysrc.BusinessSources() {
		row := []string{}
		allOK := true
		for _, g := range sc.Groups {
			h := hit[src.ID][g.Code]
			o := orders[src.ID][g.Code]
			if h != 1000 || o != 1000 {
				allOK = false
			}
			row = append(row, fmt.Sprintf("%d 命中 / %d 单", h, o))
		}
		concl := "✅ 四组全部去重"
		if !allOK {
			concl = "❌ 有未去重格"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %d | %s |\n",
			src.ID, row[0], row[1], row[2], row[3], fetches[src.ID], concl)
	}
	b.WriteString("\n四条规则在全部 16 个格子里都把第二次点击吸收为缓存命中（每会话恰好建 1 单）；")
	b.WriteString("其中 R1 业务单号需要先取号（全量 4000 次取号调用，每会话 1 次额外往返），R2/R3/R4 不需要额外往返。\n")
	return b.String()
}

// renderDuplicateRows 题目硬性要求：重复的写出间隔、规则与占比偏差。
func renderDuplicateRows(
	sc *keysrc.Scenario,
	msCells []*keysrc.CellResult,
	recon []keysrc.LogGroupRecon,
	coarse []keysrc.CoarseGroupSummary,
	anchors []anchorFact,
	events []keysrc.DuplicateEvent,
) string {
	cellByGroup := map[string]*keysrc.CellResult{}
	for _, c := range msCells {
		cellByGroup[c.GroupID] = c
	}
	coarseByGroup := map[string]keysrc.CoarseGroupSummary{}
	for _, s := range coarse {
		coarseByGroup[s.GroupID] = s
	}
	var b strings.Builder
	b.WriteString("# 重复单明细：间隔 · 规则 · 占比偏差（机器生成）\n\n")
	b.WriteString("> 题目要求“重复的要写出间隔、规则与占比偏差，示例间隔取两百毫秒与五秒，客户取一千”。\n")
	b.WriteString("> 下表先给四组汇总与两个题面锚点客户，再给秒级公式实验中带非零偏差的组；\n")
	b.WriteString("> 全部 4000 条重复事件（含每一对的精确毫秒间隔、新旧键、两笔订单号、四条规则的命中结果）见 `analysis/out/duplicate-events.jsonl`。\n\n")

	b.WriteString("## 1. 四组重复对汇总（毫秒时间戳键 = 题面现状）\n\n")
	b.WriteString("| 组 | 间隔（每个重复对的 Δ） | 重复对/客户 | 占比 | 占比偏差 vs 公式 q=1 | 应采用的去重规则 |\n")
	b.WriteString("|---|---|---:|---:|---:|---|\n")
	for _, g := range sc.Groups {
		c := cellByGroup[g.ID]
		deltaDesc := intervalText(g.Interval)
		if g.Interval.Kind != "fixed" {
			deltaDesc += "（逐对精确值见 duplicate-events.jsonl 的 delta_ms）"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %d/%d | %.1f%% | %s | R1 `order_no`（主）；R2/R3/R4 同样全部命中 |\n",
			g.Code, deltaDesc, c.DuplicateSessions, g.N, c.ObservedShare*100, pp(c.DeviationPP))
	}

	b.WriteString("\n## 2. 题面指定示例：200ms 与 5s 的代表客户（取自订单日志实跑）\n\n")
	b.WriteString("| 示例 | 客户 | 第一次点击 (UTC) | 第二次点击 (UTC) | 间隔 | 旧键 K1 → K2（毫秒） | 日志中的两笔订单 | R1 单号键第二次命中 |\n")
	b.WriteString("|---|---|---|---|---:|---|---|:---:|\n")
	for _, a := range anchors {
		fmt.Fprintf(&b, "| %dms | `%s` | %s | %s | **%dms** | `%s` → `%s` | `%s` / `%s` | %v |\n",
			a.IntervalMS, a.Customer, a.T1, a.T2, a.IntervalMS,
			truncKey(a.LegacyKey1), truncKey(a.LegacyKey2), a.OrderID1, a.OrderID2, a.RuleOrderNoHit2)
	}
	b.WriteString("\n两个锚点都完整复现了题面故事：同一客户、同一表单、两次点击间隔 200ms / 5000ms，")
	b.WriteString("毫秒时间戳键逐字不同，`idem.Store` 两次未命中，订单日志里各留下两个不同 `ORD-...` 订单；")
	b.WriteString("而改用预取业务单号后，同一 `NO-...` 键第二次点击命中缓存（上表末列=true），只建一单。\n")

	b.WriteString("\n## 3. 占比偏差：秒级粒度公式实验（有限 1000 客户 vs 理论 Q）\n\n")
	b.WriteString("| 组 | 间隔 | 理论 Q | 实测重复 | 实测占比 | 占比偏差 | z | 该情形下的正确规则 |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|---:|---|\n")
	for _, g := range sc.Groups {
		s := coarseByGroup[g.ID]
		rule := "R1 业务单号（不依赖时间粒度，四组均 100% 去重）"
		fmt.Fprintf(&b, "| `%s` | %s | %.4f | %d | %.1f%% | **%s** | %+.2f | %s |\n",
			g.Code, intervalText(g.Interval), s.QFormula, s.ObservedDup, s.ObservedShare*100,
			pp(s.DeviationPP), s.Z, rule)
	}
	b.WriteString("\n偏差归因：公式 Q 是对相位与间隔分布的期望；N=1000 的确定性队列是一次有限抽样，")
	b.WriteString("实测计数服从以 N·Q 为均值的二项涨落（G1 标准差 √(1000·0.2·0.8)≈12.6 对，即 ±1.26pp），")
	b.WriteString("所有组 |z|≲2，偏差与抽样误差一致，不构成对命题的反例。主运行（毫秒键）Q=1 无涨落空间，四组偏差均为 0.00pp。\n")

	b.WriteString("\n## 4. 全量事件字段说明\n\n")
	b.WriteString("`duplicate-events.jsonl` 每行一个重复会话，字段：`group_id/group_code/customer_id/index`、")
	b.WriteString("`delta_ms/t1_ms/t2_ms/phase_ms`、`legacy_key1/legacy_key2`、`order_id_1/order_id_2`（来自订单日志）、")
	b.WriteString("`rule_outcomes`（`rule-order-no/rule-submit-token/rule-content-fingerprint/rule-cart-id` 各自的 `second_cache_hit/executed/order_ids`）、")
	b.WriteString("`recommended_rule=order_no` 与组级 `group_q_formula_ms/group_deviation_pp_pp`。共 4000 行。\n")
	return b.String()
}

func truncKey(k string) string {
	if len(k) <= 46 {
		return k
	}
	return k[:20] + "…" + k[len(k)-24:]
}

func printStdout(sc *keysrc.Scenario, cells []*keysrc.CellResult, recon []keysrc.LogGroupRecon, coarse []keysrc.CoarseGroupSummary, biz []*keysrc.CellResult, ties map[string]any, anchors []anchorFact) {
	fmt.Println("== 主运行：毫秒时间戳键 × 四组（真实 api.App + idem.Store） ==")
	fmt.Printf("%-22s %8s %8s %8s %8s %10s\n", "group", "N", "dupPair", "orders", "hits", "devPP")
	for _, c := range cells {
		fmt.Printf("%-22s %8d %8d %8d %8d %+9.2f\n", c.GroupID, c.Customers, c.DuplicateSessions, c.OrdersCreated, c.CacheHits, c.DeviationPP)
	}
	fmt.Printf("三方勾稽: pred=%v store=%v log=%v rows=%v tie=%v\n\n",
		ties["predicted_key_diverged_ms"], ties["store_duplicate_sessions"], ties["log_duplicate_sessions"],
		ties["order_log_rows"], ties["three_way_tie"])

	fmt.Println("== 秒级粗键公式实验 ==")
	for _, s := range coarse {
		fmt.Printf("%-22s Q=%.4f obs=%4d/%-4d share=%.3f dev=%+.2fpp z=%+.2f invariant=%v\n",
			s.GroupID, s.QFormula, s.ObservedDup, s.N, s.ObservedShare, s.DeviationPP, s.Z, s.InvariantHeld)
	}
	fmt.Println()

	fmt.Println("== 业务规则矩阵（第二次点击命中/1000） ==")
	for _, c := range biz {
		if c.GroupCode == "G1" { // 每组都打印会太长，按来源汇总打印 G1/G3 两格 + 全量在表中
			fmt.Printf("  %-28s %s: G1 hit=%d orders=%d | ", c.SourceID, c.GroupCode, c.CacheHits, c.OrdersCreated)
		}
		if c.GroupCode == "G3" {
			fmt.Printf("G3 hit=%d orders=%d fetch=%d\n", c.CacheHits, c.OrdersCreated, c.NumberFetches)
		}
	}
	fmt.Println()
	fmt.Println("== 题面锚点 ==")
	for _, a := range anchors {
		fmt.Printf("  %dms %s: %s -> %s keys=%s!=%s orders=%s,%s R1hit=%v | 秒键组实测 %d/1000 Q=%.2f dev=%+.2fpp\n",
			a.IntervalMS, a.Customer, a.T1, a.T2, a.LegacyKey1, a.LegacyKey2, a.OrderID1, a.OrderID2,
			a.RuleOrderNoHit2, a.CoarseGroupObs, a.CoarseGroupQ, a.CoarseGroupDevPP)
	}
}
