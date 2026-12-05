// Command overloadlab 运行过载分级证据实验室的全部确定性场景，
// 把总账、监控流、降级集合、自检与 Markdown 表格写入 artifacts/overload。
//
// 用法：
//
//	go run ./cmd/overloadlab [-out artifacts/overload]
package main

import (
	"flag"
	"fmt"
	"os"

	"gosvc/internal/overload"
)

func main() {
	out := flag.String("out", "artifacts/overload", "产物输出目录")
	flag.Parse()

	cfg := overload.DefaultConfig()
	lab := overload.NewLab(cfg)
	fmt.Printf("[overloadlab] 目录 N=%d / N=%d，四档过载 %v，预算 B=%.0f ms/s，C=%d\n",
		lab.N6.Size, lab.N20.Size, cfg.Levels, cfg.BudgetB(), cfg.PoolConns)

	lab.RunAll()
	fmt.Printf("[overloadlab] 完成 %d 个场景\n", len(lab.Order))

	findings := lab.BuildFindings()
	rep := lab.RunChecks(findings)

	if err := lab.WriteArtifacts(*out, findings, rep); err != nil {
		fmt.Fprintln(os.Stderr, "写产物失败:", err)
		os.Exit(1)
	}

	fmt.Printf("[overloadlab] 自检 %d 项：PASS=%d FAIL=%d\n", rep.Total, rep.Passed, rep.Failed)
	for _, c := range rep.Checks {
		mark := "PASS"
		if !c.OK {
			mark = "FAIL"
		}
		fmt.Printf("  [%s] %s %s | %s\n", mark, c.ID, c.Name, c.Detail)
	}
	fmt.Printf("[overloadlab] 产物已写入 %s（tables.md / findings.json / checks.json / *.jsonl）\n", *out)

	if rep.Failed > 0 {
		os.Exit(2)
	}
}
