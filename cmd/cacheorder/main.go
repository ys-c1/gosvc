// Command cacheorder 运行缓存—数据库双写顺序的四组对照模拟、对账比对与
// 串行化吞吐基准，并把 JSON/CSV/SVG/Markdown 产物写到 artifacts/cacheorder。
//
//	go run ./cmd/cacheorder sim   [--out artifacts/cacheorder] [--quick] [--skip-bench]
//	go run ./cmd/cacheorder bench [--out artifacts/cacheorder]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gosvc/internal/cacheorder"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	rest := os.Args[2:]

	switch cmd {
	case "sim":
		runSim(rest)
	case "bench":
		runBenchOnly(rest)
	case "chart":
		runChart(rest)
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: cacheorder <sim|bench|chart> [flags]")
	fmt.Fprintln(os.Stderr, "  sim    运行四组顺序×并发(10/1000)模拟、种子复制与吞吐基准，写出全部产物")
	fmt.Fprintln(os.Stderr, "  bench  仅运行串行化吞吐基准并写 throughput.csv")
	fmt.Fprintln(os.Stderr, "  chart  从 results.json 重新生成 chart.svg")
}

func defaultOut() string {
	// 从仓库根运行时默认 artifacts/cacheorder；否则落在当前目录下。
	if _, err := os.Stat("go.mod"); err == nil {
		return filepath.Join("artifacts", "cacheorder")
	}
	return "artifacts-cacheorder"
}

func runSim(rest []string) {
	fs := flag.NewFlagSet("sim", flag.ExitOnError)
	out := fs.String("out", defaultOut(), "产物目录")
	quick := fs.Bool("quick", false, "只跑 4 个复制种子（冒烟用）")
	skipBench := fs.Bool("skip-bench", false, "跳过真实 goroutine 吞吐基准")
	benchDurMS := fs.Int("bench-ms", 1000, "每个基准单元持续毫秒")
	_ = fs.Parse(rest)

	seeds := cacheorder.DefaultSweepSeeds()
	if *quick {
		seeds = seeds[:4]
	}
	fmt.Printf("[cacheorder] out=%s sweep_seeds=%d bench=%v\n", *out, len(seeds), !*skipBench)
	rep, err := cacheorder.RunAll(*out, seeds, time.Duration(*benchDurMS)*time.Millisecond, !*skipBench)
	if err != nil {
		fmt.Fprintln(os.Stderr, "run failed:", err)
		os.Exit(1)
	}

	fmt.Println("[cacheorder] canonical 结果（C=10 / C=1000）：")
	fmt.Printf("%-4s %-6s %8s %8s %8s %8s %8s %10s\n",
		"组", "C", "读次数", "脏读", "片段", "对账", "覆盖%", "条数偏差%")
	for _, r := range rep.Canonical {
		fmt.Printf("%-4s %-6d %8d %8d %8d %8d %8.1f %10.1f\n",
			r.Group.Code, r.Config.Concurrency,
			r.Summary.Reads, r.Summary.StaleReads,
			r.Summary.TrueEpisodes, r.Summary.ReconRecords,
			r.Summary.CoveragePct, r.Summary.CountDevPct)
	}
	fmt.Printf("[cacheorder] 产物已写入 %s\n", *out)
}

func runBenchOnly(rest []string) {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	out := fs.String("out", defaultOut(), "产物目录")
	durMS := fs.Int("ms", 1000, "每个单元持续毫秒")
	_ = fs.Parse(rest)

	rows := cacheorder.RunThroughputBench(time.Duration(*durMS) * time.Millisecond)
	collapse := cacheorder.BenchCollapseFromRows(rows)
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mkdir:", err)
		os.Exit(1)
	}
	if err := cacheorder.WriteBenchCSV(filepath.Join(*out, "throughput.csv"), rows); err != nil {
		fmt.Fprintln(os.Stderr, "write csv:", err)
		os.Exit(1)
	}
	if err := cacheorder.WriteCollapseCSV(filepath.Join(*out, "throughput_collapse.csv"), collapse); err != nil {
		fmt.Fprintln(os.Stderr, "write csv:", err)
		os.Exit(1)
	}
	for _, c := range collapse {
		fmt.Printf("%-10s C=%-4d concurrent=%8.0f ops/s  serialized=%8.0f ops/s  collapse=%5.1f%%\n",
			c.WorkloadID, c.Concurrency, c.Concurrent, c.Serialized, c.CollapsePct)
	}
	fmt.Printf("[cacheorder] bench CSV 已写入 %s\n", *out)
}

func runChart(rest []string) {
	fs := flag.NewFlagSet("chart", flag.ExitOnError)
	resultsPath := fs.String("results", "", "results.json 路径（默认 artifacts/cacheorder/results.json）")
	outPath := fs.String("out", "", "chart.svg 输出路径（默认与 results.json 同目录）")
	_ = fs.Parse(rest)

	rp := *resultsPath
	if rp == "" {
		rp = filepath.Join(defaultOut(), "results.json")
	}
	op := *outPath
	if op == "" {
		op = filepath.Join(filepath.Dir(rp), "chart.svg")
	}
	b, err := os.ReadFile(rp)
	if err != nil {
		fmt.Fprintln(os.Stderr, "read results:", err)
		os.Exit(1)
	}
	var rep cacheorder.Report
	if err := json.Unmarshal(b, &rep); err != nil {
		fmt.Fprintln(os.Stderr, "parse results:", err)
		os.Exit(1)
	}
	if err := cacheorder.WriteChartSVG(op, rep.Canonical); err != nil {
		fmt.Fprintln(os.Stderr, "write chart:", err)
		os.Exit(1)
	}
	fmt.Printf("[cacheorder] chart 已写入 %s（canonical cells=%d）\n", op, len(rep.Canonical))
}
