// Command crosslab 运行跨库报表拼接证据实验室：
// 生成确定性慢查询日志，实跑串行/并行/聚合三种执行、并行度扫描与连接压力实验，
// 把全部 JSON/JSONL/Markdown 产物写到 -out 目录，并执行内置断言。
package main

import (
	"flag"
	"fmt"
	"os"
	"sort"

	"gosvc/internal/crossreport"
)

func main() {
	out := flag.String("out", "artifacts/crossdb", "产物输出目录")
	flag.Parse()

	b, err := crossreport.Run(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "crosslab run failed:", err)
		os.Exit(1)
	}

	pass, fail := 0, 0
	var failed []crossreport.Check
	for _, c := range b.Checks {
		if c.OK {
			pass++
		} else {
			fail++
			failed = append(failed, c)
		}
	}

	fmt.Println("======================================================================")
	fmt.Printf("crosslab: records=%d cells=%d agg=%d deadline_demo=%d timeout_events=%d\n",
		b.RecordCount, len(b.MatrixCells), len(b.AggCells), len(b.DeadlineDemo), len(b.TimeoutEvents))
	fmt.Printf("outputs: %s\n", *out)
	fmt.Println("----------------------------------------------------------------------")
	for _, c := range b.Checks {
		mark := "PASS"
		if !c.OK {
			mark = "FAIL"
		}
		fmt.Printf("[%s] %s :: %s\n", mark, c.Name, c.Detail)
	}
	fmt.Println("----------------------------------------------------------------------")

	// 头条数字速览，便于报告引用。
	type tos struct {
		k, rid string
		basis  float64
	}
	var serialTO []tos
	for _, c := range b.MatrixCells {
		if c.Mode == crossreport.ModeSerial && c.TimedOut {
			serialTO = append(serialTO, tos{fmt.Sprintf("K=%d", c.GroupK), c.ReportID, c.BasisMS})
		}
	}
	sort.Slice(serialTO, func(i, j int) bool { return serialTO[i].basis > serialTO[j].basis })
	fmt.Printf("serial timeouts (%d):\n", len(serialTO))
	for _, t := range serialTO {
		fmt.Printf("  %s %s basis=%.0fms overrun=%.0fms\n", t.k, t.rid, t.basis, t.basis-1500)
	}
	for _, st := range b.Stress {
		fmt.Printf("stress %-28s peak=%d maxQueue=%.1fms timeouts=%d/%d wall=%.0fms\n",
			st.Config.Name, st.PeakTotalConns, st.MaxQueueWaitMS, st.TimeoutRequests, st.Config.Concurrency, st.WallMS)
	}
	fmt.Printf("LAB CHECKS: %d PASS / %d FAIL\n", pass, fail)
	if fail > 0 {
		for _, c := range failed {
			fmt.Fprintf(os.Stderr, "FAILED CHECK: %s :: %s\n", c.Name, c.Detail)
		}
		os.Exit(1)
	}
}
