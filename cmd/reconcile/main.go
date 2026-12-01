// Command reconcile 独立读取 artifacts/startup-groups.json 与
// artifacts/release-records.json，重做“四组启动耗时错误率 × 发布记录”核对，
// 输出 reconciliation.json 与 reconciliation.md。
//
//	go run ./cmd/reconcile [--groups artifacts/startup-groups.json]
//	                       [--records artifacts/release-records.json]
//	                       [--out-json artifacts/reconciliation.json]
//	                       [--out-md artifacts/reconciliation.md]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"gosvc/internal/rollout"
)

func main() {
	groupsPath := flag.String("groups", "artifacts/startup-groups.json", "四组实验结果文件（evidence 的 Bench JSON）")
	recordsPath := flag.String("records", "artifacts/release-records.json", "发布记录台账文件")
	outJSON := flag.String("out-json", "artifacts/reconciliation.json", "核对结果 JSON 输出")
	outMD := flag.String("out-md", "artifacts/reconciliation.md", "核对结果 Markdown 输出")
	threshold := flag.Float64("threshold", rollout.DefaultThresholdPct, "错误率超标阈值（百分数）")
	flag.Parse()

	benchBytes, err := os.ReadFile(*groupsPath)
	if err != nil {
		fatal("读取 groups 失败: %v", err)
	}
	var bench rollout.Bench
	if err := json.Unmarshal(benchBytes, &bench); err != nil {
		fatal("解析 groups 失败: %v", err)
	}

	recBytes, err := os.ReadFile(*recordsPath)
	if err != nil {
		fatal("读取 records 失败: %v", err)
	}
	var recFile rollout.ReleaseRecordsFile
	if err := json.Unmarshal(recBytes, &recFile); err != nil {
		fatal("解析 records 失败: %v", err)
	}

	rep := rollout.Reconcile(bench.Groups, recFile.Records, *threshold)
	if err := os.WriteFile(*outJSON, rollout.MustJSON(rep), 0o644); err != nil {
		fatal("写 reconciliation.json 失败: %v", err)
	}
	if err := os.WriteFile(*outMD, []byte(rollout.RenderMarkdown(rep)), 0o644); err != nil {
		fatal("写 reconciliation.md 失败: %v", err)
	}

	fmt.Printf("核对完成：%d 组，超标（>%.1f%%）%d 组，最大核对偏差 %.2fpp，一致=%v\n",
		len(rep.Rows), *threshold, len(rep.Flagged), rep.MaxAbsDeltaPP, rep.Reconciled)
	for _, r := range rep.Rows {
		mark := "OK "
		if r.Flagged {
			mark = "OVER"
		}
		fmt.Printf("  [%s] %s 耗时=%dms 重放=%.2f%% 记录=%.2f%% Δ=%+.2fpp 超线=%+.2fpp\n",
			mark, r.GroupID, r.StartupMS, r.ReplayRatePct, r.RecordRatePct, r.DeltaPP, r.OverThresholdPP)
	}
	if len(rep.Flagged) > 0 {
		fmt.Println("\n超标组判定与占比偏差详见:", *outMD)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "reconcile: "+format+"\n", args...)
	os.Exit(2)
}
