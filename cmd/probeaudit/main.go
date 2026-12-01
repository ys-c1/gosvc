// Command probeaudit 运行四组探针周期的确定性误摘回放与发布记录核对，
// 把结果写入 artifacts/：
//
//	probe-results.json   四组完整结果（含逐条审计事件与槽位明细）
//	probe-outcomes.jsonl 全部探针原始结果（供 analysis/reconcile_check.py 独立复算）
//	reconciliation.json  严格核对结论
//	reconciliation.md    人读核对报告（总表 + 误摘>1 组明细）
//
// 核对不通过时退出码为 1，便于 Makefile / 验证脚本卡住。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gosvc/internal/probeaudit"
)

func main() {
	dataDir := flag.String("data-dir", "analysis/data", "场景与发布记录目录")
	outDir := flag.String("out", "artifacts", "产物输出目录")
	flag.Parse()

	sc, led, err := probeaudit.LoadInputs(*dataDir)
	if err != nil {
		fatal(err)
	}
	res := probeaudit.Run(sc, led, time.Now())
	rep := probeaudit.Reconcile(sc, led, res)

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fatal(err)
	}
	mustWriteJSON(filepath.Join(*outDir, "probe-results.json"), res)
	mustWriteJSON(filepath.Join(*outDir, "reconciliation.json"), rep)

	outcomes, err := os.Create(filepath.Join(*outDir, "probe-outcomes.jsonl"))
	if err != nil {
		fatal(err)
	}
	enc := json.NewEncoder(outcomes)
	for _, o := range res.Outcomes {
		if err := enc.Encode(o); err != nil {
			outcomes.Close()
			fatal(err)
		}
	}
	if err := outcomes.Close(); err != nil {
		fatal(err)
	}

	md := probeaudit.RenderMarkdown(rep, res)
	if err := os.WriteFile(filepath.Join(*outDir, "reconciliation.md"), []byte(md), 0o644); err != nil {
		fatal(err)
	}

	fmt.Printf("scenario=%s release=%s N=%d T=%dms groups=%d\n",
		sc.ScenarioID, led.ReleaseID, res.N, res.TimeoutMS, len(res.Groups))
	for _, g := range res.Groups {
		fmt.Printf("  %s P=%5dms rho=%.4f band=[%.3f,%.3f] quota=%2d | J1候选=%2d 误摘=%2d 暂扣=%2d (r=%.2f%% Δ=%+.2fpp) | J2候选=%2d 正确摘除=%2d 暂扣=%2d | 发布摘除匹配=%d\n",
			g.GroupID, g.PeriodMS, g.Rho, g.BandLo, g.BandHi, g.GuardQuota,
			g.J1CandidateTransitions, g.J1AdmittedMisremoved, g.J1GuardHeld,
			g.MisremoveRatio*100, g.TimingDeviationPP,
			g.J2CandidateTransitions, g.J2AdmittedCorrect, g.J2GuardHeld,
			g.ReleaseDrainEvents)
	}
	if rep.Reconciled {
		fmt.Println("reconciliation: OK（发布台账 24 条双向匹配，无未归类摘除，四组齐全）")
	} else {
		fmt.Fprintln(os.Stderr, "reconciliation: FAIL")
		for _, e := range rep.Errors {
			fmt.Fprintln(os.Stderr, "  -", e)
		}
		os.Exit(1)
	}
}

func mustWriteJSON(path string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fatal(err)
	}
	b = append(b, '\n')
	if err := os.WriteFile(path, b, 0o644); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "probeaudit:", err)
	os.Exit(2)
}
