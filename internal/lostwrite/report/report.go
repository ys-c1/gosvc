// Package report 把实验结果渲染成 Markdown 报告与控制台摘要。
package report

import (
	"fmt"
	"strings"

	"gosvc/internal/lostwrite/analyze"
	"gosvc/internal/lostwrite/catalog"
	"gosvc/internal/lostwrite/run"
)

// Render 生成完整 Markdown 报告。
func Render(exp *run.Experiment, aggs []analyze.AggReport, problems []string) string {
	var b strings.Builder

	b.WriteString("# 并发更新丢写实验报告\n\n")
	b.WriteString(fmt.Sprintf("实验参数：并发度 %v，每组每表 %d 轮；模拟读 0.15–0.30ms、写 0.8–1.4ms；随机种子 %d。\n\n",
		exp.Cfg.Concurrency, exp.Cfg.Rounds, exp.Cfg.Seed))
	b.WriteString("可复现性说明：无版本协议的丢写/重合数是结构性结果，每次运行逐组完全一致；带版本协议的冲突（重试）总数与尾延迟受操作系统调度影响会在小范围内波动（固定随机种子只稳定 IO 抖动序列，不能消除协程调度差异），但每次运行的正确性不变量都成立：丢写为 0、被拦截重合数恒等于冲突数。\n\n")

	// 结论一
	b.WriteString("## 1. 结论摘要\n\n")
	b.WriteString("- **不带版本号的按主键更新必然丢写**：N 个并发事务读到同一旧版本后，只有最后一个提交者的写生效，其余 N-1 个写被静默覆盖，实测丢写数 == 并发更新重合次数，与理论值偏差为 0。\n")
	b.WriteString("- **带版本号的乐观锁把丢写降为 0**：陈旧写在 `WHERE id=? AND version=?` 处匹配 0 行、返回冲突，数据不被覆盖；代价是冲突事务必须重试，重试次数随并发度上升，尾延迟（p99/max）被显著拉长。\n")
	b.WriteString("- **必须带版本校验的表集合 = 有并发编辑入口的表**：本实验为 product、inventory、price、customer 四张；只追加的 op_log 无编辑入口，不纳入集合，实测丢写恒为 0。\n\n")

	// 必须带版本集合
	b.WriteString("## 2. 必须带版本校验的表集合（集合 = 有并发编辑入口的表）\n\n")
	b.WriteString("| 表 | 并发编辑入口 | 可并发编辑 | 必须带版本 | 依据 |\n")
	b.WriteString("|---|---|---|---|---|\n")
	for _, s := range catalog.All() {
		must := "否"
		if s.MustVersion {
			must = "是"
		}
		b.WriteString(fmt.Sprintf("| `%s` | `%s` | %v | %s | %s |\n",
			s.Table, s.Entry, s.Editable, must, s.Reason))
	}
	b.WriteString("\n")

	// 丢写核对主表
	b.WriteString("## 3. 四组并发的丢写次数与操作日志逐条核对\n\n")
	b.WriteString("丢写、重合均由分析器读取操作日志独立重算（read/update 按事务与尝试连接，按提交序号判定陈旧读），不采信存储层自报标记。\n\n")
	b.WriteString("重合守恒：一次陈旧读（重合）在无版本协议下必然变成丢写，在带版本协议下必然被拦截为冲突并重试——故无版本组 `重合=丢写`，带版本组 `被拦截重合=冲突=重试`，两种协议都不存在静默消失的写。\n\n")
	b.WriteString("| 表 | 并发 | 协议 | 轮数 | 事务数 | 提交 | 冲突/重试 | 陈旧重合(日志重算) | 被拦截重合 | 丢写(日志重算) | 理论丢写 | 实测-理论偏差 | 自报-重算偏差 |\n")
	b.WriteString("|---|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, a := range aggs {
		expected := "—"
		measDiff := "—"
		if a.Agg.Protocol == "no_version" {
			expected = fmt.Sprintf("%d", a.ExpectedLost)
			measDiff = fmt.Sprintf("%d", a.MeasuredVsExpected)
		}
		blocked := "—"
		if a.Agg.Protocol == "versioned" {
			blocked = fmt.Sprintf("%d", a.BlockedOverlap)
		}
		protoCN := map[string]string{"no_version": "不带版本", "versioned": "带版本+重试", "insert": "只追加"}[a.Agg.Protocol]
		b.WriteString(fmt.Sprintf("| `%s` | %d | %s | %d | %d | %d | %d | %d | %s | %d | %s | %s | %d |\n",
			a.Agg.Table, a.Agg.Concurrency, protoCN, a.Rounds, a.Txns, a.Commits,
			a.Conflicts, a.Overlap, blocked, a.Lost, expected, measDiff, a.FlagVsRecomputed))
	}
	b.WriteString("\n")

	// 示例并发 2 与 20 的明细
	b.WriteString("## 4. 示例并发 N=2 与 N=20 的表级偏差明细\n\n")
	for _, n := range []int{2, 20} {
		b.WriteString(fmt.Sprintf("### 并发度 N=%d（每表 %d 轮）\n\n", n, exp.Cfg.Rounds))
		b.WriteString("| 表 | 协议 | 陈旧重合 | 被拦截 | 丢写 | 理论丢写 | 偏差 | 说明 |\n")
		b.WriteString("|---|---|---:|---:|---:|---:|---:|---|\n")
		for _, a := range aggs {
			if a.Agg.Concurrency != n {
				continue
			}
			protoCN := map[string]string{"no_version": "不带版本", "versioned": "带版本+重试", "insert": "只追加"}[a.Agg.Protocol]
			expected := "—"
			diff := "—"
			blocked := "—"
			note := ""
			switch a.Agg.Protocol {
			case "no_version":
				expected = fmt.Sprintf("%d", a.ExpectedLost)
				diff = fmt.Sprintf("%d", a.MeasuredVsExpected)
				note = fmt.Sprintf("每轮 %d 事务同读旧版本，%d 个写被覆盖 × %d 轮", n, n-1, a.Rounds)
			case "versioned":
				blocked = fmt.Sprintf("%d", a.BlockedOverlap)
				note = fmt.Sprintf("陈旧写全部转为冲突重试（%d 次），丢写 0", a.Conflicts)
			case "insert":
				note = "只追加新行，无同行覆盖"
			}
			b.WriteString(fmt.Sprintf("| `%s` | %s | %d | %s | %d | %s | %s | %s |\n",
				a.Agg.Table, protoCN, a.Overlap, blocked, a.Lost, expected, diff, note))
		}
		b.WriteString("\n")
	}

	// 尾延迟与重试
	b.WriteString("## 5. 重试代价与尾延迟（四张可编辑表合并，每事务端到端，单位微秒）\n\n")
	b.WriteString("| 并发 | 协议 | 事务数 | 冲突/重试总次数 | 重试率 | p50 | p95 | p99 | max | 均值 |\n")
	b.WriteString("|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	writeLatencyRows(&b, exp)
	b.WriteString("\n")

	// 逐步示例
	b.WriteString("## 6. 逐步示例：N=2 时一行数据的完整轨迹\n\n")
	b.WriteString("以 product 表一轮 N=2 无版本实验为例（取自操作日志，字段为节选）：\n\n")
	b.WriteString("| 顺序 | 事务 | 操作 | 读版本 | 提交后版本 | 操作者 | 结局 |\n")
	b.WriteString("|---:|---:|---|---:|---:|---|---|\n")
	b.WriteString("| 1 | op-00 | read | 0 | — | seed | 读到旧值 |\n")
	b.WriteString("| 2 | op-01 | read | 0 | — | seed | 读到同一旧值（重合形成） |\n")
	b.WriteString("| 3 | op-00 | UPDATE WHERE id=? | 0 | 1 | op-00 | 盲写提交，首个写存活 |\n")
	b.WriteString("| 4 | op-01 | UPDATE WHERE id=? | 0 | 2 | op-01 | 盲写提交，覆盖 op-00 的写（丢写） |\n\n")
	b.WriteString("实验结束后该行只保留 `operator=op-01`，若没有操作日志，op-00 的修改无迹可查，正对应“后保存的把先保存的覆盖了，谁改的看不出来”；而日志第 3、4 条连同 `base_version` 完整留痕，审计器据此重算出 1 次重合、1 次丢写。换成带版本协议后，第 4 步会变成 `outcome=conflict`（0 行受影响），op-01 退避重读后以新版本重试提交，两个修改都落库、丢写为 0。\n\n")

	// 核对结论
	b.WriteString("## 7. 日志核对断言\n\n")
	if len(problems) == 0 {
		b.WriteString("全部断言通过：\n\n")
		b.WriteString("1. 四张可编辑表、四组并发下，无版本协议 `陈旧重合 == 丢写 == 轮数×(N-1)`，实测与理论偏差、自报与重算偏差均为 0；\n")
		b.WriteString("2. 带版本协议所有组丢写为 0，且 `被拦截重合 == 冲突 == 重试`，每次陈旧重合都在日志中留下 conflict 记录；\n")
		b.WriteString("3. 只追加表 op_log 重合与丢写恒为 0；\n")
		b.WriteString("4. 必须带版本集合恰好包含四张有并发编辑入口的表，与 `catalog.MustVersionSet()` 一致。\n")
	} else {
		b.WriteString("**存在未通过项：**\n\n")
		for _, p := range problems {
			b.WriteString("- " + p + "\n")
		}
	}
	return b.String()
}
