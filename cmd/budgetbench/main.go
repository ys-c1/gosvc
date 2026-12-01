// Command budgetbench 运行三层中间件预算分配实验，
// 把四组方案在两种超时纪律下的压测记录写入 artifacts/budget/。
//
// 用法：
//
//	go run ./cmd/budgetbench -out artifacts/budget
//	go run ./cmd/budgetbench -requests 600 -workers 16
package main

import (
	"flag"
	"fmt"
	"os"

	"gosvc/internal/budgetbench"
)

func main() {
	out := flag.String("out", "artifacts/budget", "产物输出目录")
	requests := flag.Int("requests", 1200, "每方案每模式压测请求数")
	workers := flag.Int("workers", 32, "并发 worker 数")
	seed := flag.Int64("seed", 20261202, "场景脚本随机种子")
	worstN := flag.Int("worst-n", 24, "最坏路径每格样本数")
	flag.Parse()

	cfg := budgetbench.DefaultConfig()
	cfg.OutDir = *out
	cfg.Requests = *requests
	cfg.Workers = *workers
	cfg.Seed = *seed
	cfg.WorstN = *worstN

	if err := budgetbench.Run(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "budgetbench failed:", err)
		os.Exit(1)
	}
}
