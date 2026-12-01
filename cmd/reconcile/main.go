// Command reconcile 是幂等三态缺陷的并发对账实验：
// 对四组并发度（2/4/8/16）分别跑缺陷基线与修复后的三态 Store，
// 把“响应记录”与“业务台账”逐轮核对，输出 records.json 与 summary.md。
//
//	go run ./cmd/reconcile
//	go run ./cmd/reconcile -rounds 64 -out artifacts/reconcile
package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"
)

func main() {
	outDir := flag.String("out", "artifacts/reconcile", "对账记录输出目录")
	rounds := flag.Int("rounds", roundsDefault, "每个 (实现, 并发度) 组合的轮数")
	flag.Parse()

	lg := NewLedger()
	cfg := ConfigSnapshot{
		Levels:             append([]int(nil), levels...),
		Rounds:             *rounds,
		StepDelayMS:        stepDelay.Milliseconds(),
		PendingTTLSeconds:  float64(pendingTTL) / float64(time.Second),
		ResultTTLSeconds:   float64(resultTTL) / float64(time.Second),
		BaselineTTLSeconds: float64(resultTTL) / float64(time.Second),
		Barrier:            "close(start) 同时释放 C 个 goroutine",
	}

	fmt.Fprintf(os.Stderr, "reconcile: levels=%v rounds=%d pendingTTL=%s\n", cfg.Levels, cfg.Rounds, pendingTTL)

	cells, reqs := runMatrix(&cfg, lg)
	timeoutReport := runTimeoutScenario(lg)

	report := &Report{
		GeneratedAt: time.Now(),
		GoVersion:   runtime.Version(),
		Module:      "gosvc",
		Config:      cfg,
		Cells:       cells,
		Requests:    reqs,
		Ledger:      lg.Snapshot(),
		Timeout:     timeoutReport,
	}
	verify(report)

	jsonPath, mdPath, err := writeArtifacts(*outDir, report)
	if err != nil {
		fmt.Fprintln(os.Stderr, "写对账记录失败:", err)
		os.Exit(2)
	}

	fmt.Print(renderMarkdown(report))
	fmt.Fprintf(os.Stderr, "\nreconcile: wrote %s and %s (allPass=%v)\n", jsonPath, mdPath, report.AllPass)
	if !report.AllPass {
		os.Exit(1)
	}
}
