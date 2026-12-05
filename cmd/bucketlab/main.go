// Command bucketlab 跑通请求耗时分桶分析流水线：
// 反例族构造、命中率定律验证、粗/细分桶对照与粒度可行区间求解，
// 并把报告与表格写到 artifacts/（可用 -out 改目录）。
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"gosvc/internal/latency"
)

func main() {
	out := flag.String("out", "artifacts", "产物输出目录")
	reps := flag.Int("mc-reps", 80, "蒙特卡洛重复次数（符号翻转与探针漏判）")
	noWrite := flag.Bool("no-write", false, "只打印终端表，不写产物文件")
	flag.Parse()

	a := latency.Pipeline(*reps)
	fmt.Print(a.Console())

	if *noWrite {
		return
	}
	dir := *out
	if !filepath.IsAbs(dir) {
		if cwd, err := os.Getwd(); err == nil {
			dir = filepath.Join(cwd, dir)
		}
	}
	if err := a.WriteArtifacts(dir); err != nil {
		fmt.Fprintf(os.Stderr, "写入产物失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("\n产物已写入: %s\n", dir)
	fmt.Println("  - bucket-report.md")
	fmt.Println("  - bucket-tables.json")
	fmt.Println("  - size-buckets-main.csv / hitrate-sweep.csv / counterexample-family.csv / granularity-sweep.csv")
}
