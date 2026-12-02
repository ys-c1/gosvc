// lostwrite 命令跑完整并发丢写实验，落操作日志与 Markdown 报告，并打印控制台摘要。
//
// 用法：
//
//	go run ./cmd/lostwrite [输出目录]   # 默认 artifacts/lostwrite
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"gosvc/internal/lostwrite/analyze"
	"gosvc/internal/lostwrite/catalog"
	"gosvc/internal/lostwrite/report"
	"gosvc/internal/lostwrite/run"
	"gosvc/internal/lostwrite/table"
)

func main() {
	outDir := "artifacts/lostwrite"
	if len(os.Args) > 1 {
		outDir = os.Args[1]
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		fatal(err)
	}

	cfg := run.DefaultConfig()
	fmt.Printf("开始实验：表 5 张（可编辑 4 张 + 只追加 1 张），并发 %v，每组每表 %d 轮\n",
		cfg.Concurrency, cfg.Rounds)
	exp := run.Execute(cfg)

	// 1. 全量操作日志逐条落 JSONL。
	logPath := filepath.Join(outDir, "ops_log.jsonl")
	if err := writeJSONL(logPath, exp.Ops); err != nil {
		fatal(err)
	}
	fmt.Printf("操作日志已写出：%s（%d 条）\n", logPath, len(exp.Ops))

	// 2. 仅依据日志独立重算并核对。
	groups := analyze.Run(exp.Ops)
	aggs := analyze.Aggregate(groups)
	problems := analyze.Check(aggs)

	aggPath := filepath.Join(outDir, "audit_summary.json")
	if err := writeJSON(aggPath, aggs); err != nil {
		fatal(err)
	}

	// 3. Markdown 报告。
	md := report.Render(exp, aggs, problems)
	reportPath := filepath.Join(outDir, "report.md")
	if err := os.WriteFile(reportPath, []byte(md), 0o644); err != nil {
		fatal(err)
	}
	fmt.Printf("实验报告已写出：%s\n", reportPath)

	// 4. 控制台摘要。
	printConsole(aggs, exp, problems)
	if len(problems) > 0 {
		os.Exit(1)
	}
}

func writeJSONL(path string, ops []table.Op) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, o := range ops {
		if err := enc.Encode(o); err != nil {
			return err
		}
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func printConsole(aggs []analyze.AggReport, exp *run.Experiment, problems []string) {
	fmt.Println("\n=== 丢写核对（按表 × 并发 × 协议）===")
	fmt.Printf("%-10s %-6s %-12s %8s %8s %8s %10s %10s\n",
		"表", "并发", "协议", "重合", "丢写", "理论值", "实测偏差", "自报偏差")
	for _, a := range aggs {
		expected, diff := "-", "-"
		if a.Agg.Protocol == "no_version" {
			expected = fmt.Sprintf("%d", a.ExpectedLost)
			diff = fmt.Sprintf("%d", a.MeasuredVsExpected)
		}
		fmt.Printf("%-10s %-6d %-12s %8d %8d %8s %10s %10d\n",
			a.Agg.Table, a.Agg.Concurrency, a.Agg.Protocol,
			a.Overlap, a.Lost, expected, diff, a.FlagVsRecomputed)
	}

	fmt.Println("\n=== 必须带版本校验的表集合 ===")
	set := catalog.MustVersionSet()
	for _, s := range catalog.All() {
		fmt.Printf("表 %-10s 编辑入口=%-28s 必须带版本=%v（集合命中=%v）\n",
			s.Table, s.Entry, s.MustVersion, set[s.Table])
	}

	fmt.Println("\n=== 尾延迟对照（四表合并，微秒）===")
	fmt.Printf("%-6s %-12s %10s %10s %10s %10s %10s\n",
		"并发", "协议", "p50", "p95", "p99", "max", "重试次数")
	for _, n := range exp.Cfg.Concurrency {
		for _, proto := range []string{run.ProtoNoVersion, run.ProtoVersioned} {
			txns, retries := 0, 0
			var pooled []int64
			for _, m := range exp.Metrics {
				if m.Table == "op_log" || m.Concurrency != n || m.Protocol != proto {
					continue
				}
				txns += m.Txns
				retries += m.Retries
				pooled = append(pooled, exp.Latency[run.SampleKey(m.Table, n, proto)]...)
			}
			fmt.Printf("%-6d %-12s %10d %10d %10d %10d %10d\n", n, proto,
				analyze.Percentile(pooled, 0.5), analyze.Percentile(pooled, 0.95),
				analyze.Percentile(pooled, 0.99), analyze.Percentile(pooled, 1), retries)
		}
	}

	if len(problems) == 0 {
		fmt.Println("\n核对结论：全部断言通过（丢写==重合==理论值，偏差均为 0；带版本协议丢写为 0）。")
	} else {
		fmt.Println("\n核对结论：存在未通过项：")
		for _, p := range problems {
			fmt.Println(" -", p)
		}
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "fatal:", err)
	os.Exit(1)
}
