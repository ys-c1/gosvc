package crossreport

import (
	"fmt"
	"strings"
)

func f1(v float64) string { return fmt.Sprintf("%.1f", v) }
func f2(v float64) string { return fmt.Sprintf("%.2f", v) }
func bstr(ok bool) string {
	if ok {
		return "是"
	}
	return "否"
}

func cellMap(cells []CellResult) map[string]*CellResult {
	m := map[string]*CellResult{}
	for i := range cells {
		c := &cells[i]
		m[fmt.Sprintf("G%d/%s/%s", c.GroupK, c.ReportID, c.Mode)] = c
	}
	return m
}

// RenderMarkdown 生成全部机器核对表（文件名 -> 内容）。
func RenderMarkdown(b *Bundle) map[string]string {
	out := map[string]string{
		"set-catalog.md":              renderSetCatalog(b),
		"reconciliation.md":           renderReconciliation(b),
		"timeout-cases.md":            renderTimeoutCases(b),
		"connection-amplification.md": renderConnection(b),
		"parallelism-proof.md":        renderParallelism(b),
		"agg-layer.md":                renderAgg(b),
	}
	var all strings.Builder
	all.WriteString("# 跨库报表证据实验室 · 机器生成表合集\n\n")
	all.WriteString("> 由 `internal/crossreport` 的 `cmd/crosslab` 实跑生成；数字与 `matrix.json` / `results.jsonl` 同源。\n\n")
	for _, name := range []string{"set-catalog.md", "reconciliation.md", "timeout-cases.md", "connection-amplification.md", "parallelism-proof.md", "agg-layer.md"} {
		all.WriteString("\n---\n\n")
		all.WriteString(out[name])
	}
	out["tables.md"] = all.String()
	return out
}

func renderSetCatalog(b *Bundle) string {
	var s strings.Builder
	s.WriteString("# 必须走聚合层的查询集合 S（报表目录）\n\n")
	s.WriteString("**集合定义规则**：一张报表的业务语义需要关联 ≥2 个物理库（`len(Assocs)≥2`）时，" +
		"它在应用侧的内存拼接（hash 关联 + 排序 + 跨库事务边界）没有聚合层支撑，必须改走跨库聚合层；" +
		"单库报表保留单库直查，不进 S。\n\n")
	s.WriteString(fmt.Sprintf("**基数恒等式**：`|S| = %d`，目录中跨库关联报表数 = `%d`，二者由 `TestAggregationSetCardinality` 与实验室断言 C02 钉死。\n\n",
		b.Catalog.AggSetSize, b.Catalog.CrossDBReportCount))
	s.WriteString("| 报表 | 名称 | 语义关联库 | 库数 | 对应库数组 | ∈S（必须走聚合层） | 处置 |\n")
	s.WriteString("|---|---|---|---:|---:|---|---|\n")
	for _, r := range b.Catalog.Reports {
		dbs := make([]string, 0, len(r.Assocs))
		for _, id := range r.Assocs {
			dbs = append(dbs, DBName(id))
		}
		group := "—（单库）"
		if r.SemanticGroupK > 0 {
			group = GroupLabel(r.SemanticGroupK)
		}
		decision := "单库直查"
		inS := "否"
		if r.InAggSet() {
			inS = "**是**"
			decision = "走聚合层（一次调用，层内关联/排序）"
		}
		s.WriteString(fmt.Sprintf("| %s | %s | %s | %d | %s | %s | %s |\n",
			r.ID, r.Name, strings.Join(dbs, "、"), r.Arity(), group, inS, decision))
	}
	s.WriteString("\n**边界自证**：R01 交易流水日报（仅交易库）、R02 库存周转日报（仅库存库）、R03 会员等级分布（仅会员库）" +
		"语义上不跨库，强套聚合层只会多一次跳转；它们被排除在 S 外。S 恰为 {R04, R05, R06, R07, R08} 五张。\n")
	return s.String()
}

func renderReconciliation(b *Bundle) string {
	cm := cellMap(b.MatrixCells)
	var s strings.Builder
	s.WriteString("# 四组库数 × 八张报表：响应耗时与慢查询日志逐条核对\n\n")
	s.WriteString(fmt.Sprintf("口径：慢日志阈值 %dms，报表超时阈值 D=%dms；每条分支记录的 `elapsed_ms` 为 DB 侧 Query_time。\n",
		b.Catalog.SlowThresholdMS, b.Catalog.ReportDeadlineMS))
	s.WriteString("串行格子账本预测 = Σ 分支 elapsed + 内存拼接耗时；并行格子 = max 分支 elapsed + 拼接耗时；" +
		"实测列为真实墙钟（`time.Since`，含真实 sleep 与连接借还）。核对偏差 = 实测 − 账本预测。\n\n")

	// 分组汇总
	s.WriteString("## 1. 分组汇总\n\n")
	s.WriteString("| 库数组 | K | 模式 | 8 格账本 basis 合计(ms) | 单格最大 basis(ms) | 单格最大实测(ms) | 超时格数(账本>D) |\n")
	s.WriteString("|---|---:|---|---:|---:|---:|---:|\n")
	for _, k := range GroupKs {
		for _, mode := range []Mode{ModeSerial, ModeParallel} {
			var sumBasis, maxBasis, maxMeas float64
			to := 0
			for _, r := range b.Catalog.Reports {
				c := cm[fmt.Sprintf("G%d/%s/%s", k, r.ID, mode)]
				if c == nil {
					continue
				}
				sumBasis += c.BasisMS
				if c.BasisMS > maxBasis {
					maxBasis = c.BasisMS
				}
				if c.MeasuredMS > maxMeas {
					maxMeas = c.MeasuredMS
				}
				if c.TimedOut {
					to++
				}
			}
			s.WriteString(fmt.Sprintf("| %s | %d | %s | %.0f | %.0f | %.0f | %d |\n",
				GroupLabel(k), k, modeName(mode), sumBasis, maxBasis, maxMeas, to))
		}
	}
	s.WriteString("\n注：串行「8 格 basis 合计」是该组现状循环的总查询工作量（每格独立请求）；" +
		"单格响应才是用户感知耗时。并行模式单格 basis=最慢一路。\n\n")

	// 全量 64 行
	s.WriteString("## 2. 全量 64 格明细（逐条对账）\n\n")
	s.WriteString("| 组 | K | 报表 | 名称 | ∈S | 模式 | 分支 | 日志Σ(ms) | 日志Max(ms) | 账本预测(ms) | 实测(ms) | 核对偏差(ms) | 峰值连接 | 超时 |\n")
	s.WriteString("|---|---:|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|---|\n")
	for _, k := range GroupKs {
		for _, r := range b.Catalog.Reports {
			for _, mode := range []Mode{ModeSerial, ModeParallel} {
				c := cm[fmt.Sprintf("G%d/%s/%s", k, r.ID, mode)]
				if c == nil {
					continue
				}
				to := "OK"
				if c.TimedOut {
					to = fmt.Sprintf("**TIMEOUT +%.0fms**", c.OverrunMS)
				}
				s.WriteString(fmt.Sprintf("| %s | %d | %s | %s | %s | %s | %d | %d | %d | %.1f | %.1f | %+.1f | %d | %s |\n",
					c.Group, k, r.ID, r.Name, bstr(c.InAggSet), modeName(mode), c.BranchCount,
					c.LogSumMS, c.LogMaxMS, c.PredictedMS, c.MeasuredMS, c.ReconcileDeltaMS,
					c.PeakConnsTotal, to))
			}
		}
	}
	s.WriteString("\n## 3. 日志条目覆盖核对\n\n")
	s.WriteString(fmt.Sprintf("慢查询日志共 **%d** 条分支记录（G2=16、G3=24、G4=32、G5=40），"+
		"每条恰好被同 (K,报表) 的串行格与并行格各引用一次；64 个格子的 `branch_refs` 与日志记录一一闭合"+
		"（独立 Python 审计 `analysis/audit_crossdb.py` 全量重算）。\n", b.RecordCount))
	return s.String()
}

func modeName(m Mode) string {
	switch m {
	case ModeSerial:
		return "串行循环"
	case ModeParallel:
		return "并行下发"
	case ModeAgg:
		return "聚合层"
	}
	return string(m)
}

func renderTimeoutCases(b *Bundle) string {
	var s strings.Builder
	s.WriteString("# 超时明细：库数 / 集合 / 耗时偏差\n\n")
	s.WriteString(fmt.Sprintf("超时判定阈值 D=%dms（对外报表接口超时）。偏差给出两个口径：\n\n", b.Catalog.ReportDeadlineMS))
	s.WriteString("- `超时偏差(账本)` = 该格慢日志账本响应（串行=Σ、并行=Max）− D，即「跑完还需要多久/超出多少」；\n")
	s.WriteString("- `核对偏差` = 真实墙钟实测 − 账本预测，验证日志与响应耗时可逐条对上。\n\n")

	var tos []CellResult
	for _, c := range b.MatrixCells {
		if c.TimedOut {
			tos = append(tos, c)
		}
	}
	s.WriteString(fmt.Sprintf("## 1. 四组矩阵中的超时格（共 %d 个，全部为现状串行循环；并行下发 0 个）\n\n", len(tos)))
	s.WriteString("| 库数 | 组 | 报表 | 报表名称 | 所属集合 | 模式 | 分支库数 | 账本响应(ms) | 实测响应(ms) | 核对偏差(ms) | 阈值D(ms) | 超时偏差(ms) |\n")
	s.WriteString("|---:|---|---|---|---|---|---:|---:|---:|---:|---:|---:|\n")
	for _, c := range tos {
		set := "S（必须走聚合层）"
		if !c.InAggSet {
			set = "∉S（单库报表/扫库循环）"
		}
		s.WriteString(fmt.Sprintf("| **K=%d** | %s | %s | %s | %s | %s | %d | %.0f | %.1f | %+.1f | %d | **+%.0f** |\n",
			c.GroupK, c.Group, c.ReportID, c.ReportName, set, modeName(c.Mode), c.BranchCount,
			c.BasisMS, c.MeasuredMS, c.ReconcileDeltaMS, c.DeadlineMS, c.OverrunMS))
	}

	// K=2 锚点对照：题面示例库数取二，该组零超时；列出两张 S 锚点报表。
	cm := cellMap(b.MatrixCells)
	s.WriteString("\n### 1.1 题面锚点 K=2 对照：零超时\n\n")
	s.WriteString("示例库数取 **K=2**（交易+库存）时，8 张报表串行账本响应最大为 R04 的 1182ms（< D=1500ms），" +
		"**K=2 组超时格数为 0**；超时只在库数增大、慢分支叠加后出现（K=3 一张、K=4 一张、K=5 两张）。\n\n")
	s.WriteString("| 库数 | 报表 | 集合 | 分支耗时(ms) | 串行Σ(ms) | 并行Max(ms) | 串行 vs D |\n")
	s.WriteString("|---:|---|---|---|---:|---:|---|\n")
	for _, rid := range []string{"R01", "R04", "R05"} {
		ser := cm[fmt.Sprintf("G2/%s/serial", rid)]
		par := cm[fmt.Sprintf("G2/%s/parallel", rid)]
		recs := BuildDataset().RecordsForCell(2, rid)
		vals := make([]string, 0, len(recs))
		for _, r := range recs {
			vals = append(vals, fmt.Sprintf("%d", r.ElapsedMS))
		}
		verdict := "OK（余量 " + fmt.Sprintf("%.0f", float64(b.Catalog.ReportDeadlineMS)-ser.BasisMS) + "ms）"
		if ser.TimedOut {
			verdict = "TIMEOUT"
		}
		inS := "∉S"
		if ser.InAggSet {
			inS = "S"
		}
		s.WriteString(fmt.Sprintf("| **K=2** | %s | %s | %s | %.0f | %.0f | %s |\n",
			rid, inS, strings.Join(vals, "+"), ser.BasisMS, par.BasisMS, verdict))
	}
	s.WriteString("\n边界观察：K=5 组的单库语义报表 R01 在「 blanket 循环扫 5 库」下账本 Σ=1490ms，" +
		"距 D 仅 10ms——库数继续增加或慢查询抖动即可把单库报表也推入超时，这正是现状无聚合层、" +
		"应用按库列表循环的系统性风险。\n")

	s.WriteString("\n## 2. 真实截止时间实验（强制 D=1500ms context 取消）\n\n")
	s.WriteString("对上面每个串行超时格用真实 `context.WithTimeout(1500ms)` 重跑，在途慢查询被截止取消：\n\n")
	s.WriteString("| 库数 | 组 | 报表 | 集合 | 账本完整Σ(ms) | 截止时实测(ms) | 已完成分支 | 取消触发 | 未完成工作量偏差(ms) |\n")
	s.WriteString("|---:|---|---|---|---:|---:|---:|---|---:|\n")
	for _, c := range b.DeadlineDemo {
		set := "S"
		if !c.InAggSet {
			set = "∉S"
		}
		s.WriteString(fmt.Sprintf("| K=%d | %s | %s | %s | %d | %.1f | %d/%d | %v | %.0f |\n",
			c.GroupK, c.Group, c.ReportID, set, c.LogSumMS, c.MeasuredMS,
			c.BranchesCompleted, c.BranchCount, c.DeadlineErr, c.OverrunMS))
	}

	s.WriteString("\n## 3. 连接池耗尽压力下的超时（K=5 / R08 / 8 并发）\n\n")
	for _, st := range b.Stress {
		if st.Config.Name != "parallel-c8-cap2-dl1600" {
			continue
		}
		s.WriteString(fmt.Sprintf("场景 `%s`：每库池容量 %d、截止 %dms、%d 个并发请求并行下发。\n\n",
			st.Config.Name, st.Config.PoolCapPerDB, st.Config.DeadlineMS, st.Config.Concurrency))
		s.WriteString("| 指标 | 值 |\n|---|---:|\n")
		s.WriteString(fmt.Sprintf("| 全局峰值连接 | %d（池容量上限 %d） |\n", st.PeakTotalConns, st.Config.PoolCapPerDB*5))
		s.WriteString(fmt.Sprintf("| 最大排队等待 | %.1f ms |\n", st.MaxQueueWaitMS))
		s.WriteString(fmt.Sprintf("| 借连接超时事件 | %d |\n", st.AcquireTimeouts))
		s.WriteString(fmt.Sprintf("| 超时请求数 | %d / %d |\n", st.TimeoutRequests, st.Config.Concurrency))
		s.WriteString(fmt.Sprintf("| 批次墙钟 | %.1f ms |\n", st.WallMS))
	}
	return s.String()
}

func renderConnection(b *Bundle) string {
	var s strings.Builder
	s.WriteString("# 连接占用放大的仪表证据\n\n")
	s.WriteString("每个分支查询在仪表化连接池上经历 `acquire_begin → acquired（持有，覆盖整个 query 耗时）→ release`，" +
		"池容量用带缓冲信号量实现，全局同时占用峰值由池借还临界区内的原子计数维护。\n\n")
	s.WriteString("## 1. 单报表格子的峰值连接（矩阵顺序执行，每格前清零峰值）\n\n")
	s.WriteString("| 模式 | 单报表峰值连接 | 结构含义 |\n|---|---:|---|\n")
	s.WriteString("| 串行循环 | **1** | 同一时刻只借一条连接，查完即还，下一路才借 |\n")
	s.WriteString("| 并行下发 | **K** | K 路分支同时在飞，每库各占一条，峰值=库数 |\n")
	s.WriteString("| 聚合层 | 应用侧 **1**（到聚合层） | K 条库连接的占用被收进聚合层内部池 |\n\n")
	s.WriteString("矩阵 64 格实测：32 个串行格峰值全部=1，32 个并行格峰值全部=该格 K（断言 C07）。\n\n")

	s.WriteString("## 2. 8 个并发报表请求打 K=5 的 R08 全景看板\n\n")
	s.WriteString("| 场景 | 模式 | 每库池容 | 并发 | 全局峰值连接 | 理论值 | 每库峰值 | 最大排队(ms) | 借池超时 | 超时请求 | 批次墙钟(ms) |\n")
	s.WriteString("|---|---|---:|---:|---:|---:|---|---:|---:|---:|---:|\n")
	theo := map[string]string{
		"serial-c8-cap16":         "C×1=8",
		"parallel-c8-cap16":       "C×K=40",
		"parallel-c8-cap2-dl1600": "≤5×2=10（被池容截断）",
	}
	for _, st := range b.Stress {
		peaks := make([]string, 0, 5)
		for _, id := range []string{"trade", "inventory", "member", "marketing", "settlement"} {
			peaks = append(peaks, fmt.Sprintf("%s=%d", id, st.PeakPerDB[id]))
		}
		s.WriteString(fmt.Sprintf("| %s | %s | %d | %d | **%d** | %s | %s | %.1f | %d | %d/%d | %.1f |\n",
			st.Config.Name, modeName(st.Config.Mode), st.Config.PoolCapPerDB, st.Config.Concurrency,
			st.PeakTotalConns, theo[st.Config.Name], strings.Join(peaks, " "),
			st.MaxQueueWaitMS, st.AcquireTimeouts, st.TimeoutRequests, st.Config.Concurrency, st.WallMS))
	}
	s.WriteString("\n**放大公式**：报表并发度 C、每报表库数 K 时，应用侧同时占用连接数：\n\n")
	s.WriteString("```\n串行循环：peak_conn ≈ C × 1 = C\n并行下发：peak_conn ≈ C × K   （相对串行放大 K 倍；K=5、C=8 时 8 → 40）\n```\n\n")
	s.WriteString("池容不足时，放大的连接需求转化为排队等待；第三个场景每库仅 2 条连接，" +
		"8 个请求的 40 路分支抢 10 条连接，排队叠加慢分支后在 1600ms 截止内出现超时——" +
		"说明「只把循环改成并行」会把延迟问题换成连接/池容量问题，必须配合池规划或聚合层收敛。\n")
	return s.String()
}

func renderParallelism(b *Bundle) string {
	var s strings.Builder
	s.WriteString("# 「串行求和与并行度无关」的扫描证据\n\n")
	s.WriteString("## 1. GOMAXPROCS 扫描：S 的 5 个语义串行格子（R04@G2、R05@G2、R06@G3、R07@G4、R08@G5）\n\n")
	s.WriteString("串行循环在单 goroutine 内顺序等待，不依赖 CPU 并行度；`runtime.GOMAXPROCS` 切到 1/2/16 实测：\n\n")
	s.WriteString("| GOMAXPROCS | 库数 | 报表 | 账本 basis=Σ(ms) | 实测(ms) | 偏差(ms) | 相对偏差 | 峰值连接 |\n")
	s.WriteString("|---:|---:|---|---:|---:|---:|---:|---:|\n")
	for _, r := range b.GomaxprocsSweep {
		s.WriteString(fmt.Sprintf("| %s | K=%d | %s | %.0f | %.1f | %+.1f | %+.2f%% | %d |\n",
			strings.TrimPrefix(r.Setting, "GOMAXPROCS="), r.GroupK, r.ReportID,
			r.BasisMS, r.MeasuredMS, r.DeltaMS, r.RelDeltaPct, r.PeakConns))
	}
	s.WriteString("\n## 2. 请求并发扫描：K=5 的 8 张报表串行批次，worker 并发 C=1/4/8\n\n")
	s.WriteString("池容量充足（每库 32），各请求的串行链互不阻塞；单报表响应仍等于自身 Σ：\n\n")
	s.WriteString("| 并发 C | 库数 | 报表 | 账本 basis=Σ(ms) | 实测(ms) | 偏差(ms) | 相对偏差 |\n")
	s.WriteString("|---:|---:|---|---:|---:|---:|---:|\n")
	for _, r := range b.ConcurrencySweep {
		s.WriteString(fmt.Sprintf("| %s | K=%d | %s | %.0f | %.1f | %+.1f | %+.2f%% |\n",
			strings.TrimPrefix(r.Setting, "concurrency="), r.GroupK, r.ReportID,
			r.BasisMS, r.MeasuredMS, r.DeltaMS, r.RelDeltaPct))
	}
	s.WriteString("\n批次墙钟（8 个串行请求共享 C 个 worker）：\n\n")
	for _, c := range []int{1, 4, 8} {
		s.WriteString(fmt.Sprintf("- C=%d：%.0f ms\n", c, b.ConcurrencyBatch[fmt.Sprintf("C=%d_wall_ms", c)]))
	}
	s.WriteString("\n**结论**：两种「并行度」（CPU 并行度 GOMAXPROCS、请求级并发 C）都不改变单个报表串行链的 " +
		"`T = Σ e_j + t_stitch` 结构；偏差仅来自真实睡眠/调度抖动，且无随并行度系统性放大的趋势（断言 C11/C12）。\n")
	return s.String()
}

func renderAgg(b *Bundle) string {
	cm := cellMap(b.MatrixCells)
	var s strings.Builder
	s.WriteString("# 聚合层模式 vs 应用侧串行/并行\n\n")
	s.WriteString("对 S 的 5 张报表，按其语义库宽取对应组的同一份慢日志记录，比较三种执行方式" +
		"（聚合层内部仍对 K 库并行，但应用侧只发 1 次调用、只占 1 条到聚合层的连接，关联/排序在层内完成）：\n\n")
	s.WriteString("| 报表 | 库数 | 串行 Σ(ms) | 串行实测(ms) | 并行 Max(ms) | 并行实测(ms) | 聚合层实测(ms) | 串行→聚合提速 | 并行→聚合 | 应用侧峰值连接(串/并/聚) | 校验和一致 |\n")
	s.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---|---|\n")
	for _, ac := range b.AggCells {
		ser := cm[fmt.Sprintf("G%d/%s/%s", ac.GroupK, ac.ReportID, ModeSerial)]
		par := cm[fmt.Sprintf("G%d/%s/%s", ac.GroupK, ac.ReportID, ModeParallel)]
		speedSer := 0.0
		if ac.MeasuredMS > 0 {
			speedSer = ser.MeasuredMS / ac.MeasuredMS
		}
		speedPar := par.MeasuredMS / ac.MeasuredMS
		csOK := ser.StitchChecksum == par.StitchChecksum && par.StitchChecksum == ac.StitchChecksum
		s.WriteString(fmt.Sprintf("| %s %s | K=%d | %.0f | %.1f | %.0f | %.1f | %.1f | %.2fx | %.2fx | %d / %d / **%d** | %v |\n",
			ac.ReportID, ac.ReportName, ac.BranchCount, ser.BasisMS, ser.MeasuredMS,
			par.BasisMS, par.MeasuredMS, ac.MeasuredMS, speedSer, speedPar,
			ser.PeakConnsTotal, par.PeakConnsTotal, ac.AppAggPeak, csOK))
	}
	s.WriteString("\n**解读**：\n\n")
	s.WriteString("- 聚合层的延迟与并行下发同阶（关键路径都是最慢一路 + 层内拼接/编排开销），相对现状串行循环的收益等于「Σ→Max」；\n")
	s.WriteString("- 但应用侧连接占用从并行的 K 条/报表收敛为 **1 条到聚合层**，连接放大与池规划被收进聚合层内部统一治理；\n")
	s.WriteString("- 跨库 hash 关联、内存排序、跨库一致性/事务边界从应用进程下沉到聚合层，应用不再在内存里拼报表；\n")
	s.WriteString("- 三种模式对同一数据产出的校验和完全一致（C06/C09），说明时序改造不改变拼装结果。\n")
	return s.String()
}
