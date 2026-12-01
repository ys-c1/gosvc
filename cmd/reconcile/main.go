// Command reconcile 运行订单列表/导出快照一致性的确定性证明与
// 四组并发（2/s、20/s × RC、RR）对账矩阵，并把证据写入 artifacts。
//
//	go run ./cmd/reconcile proof             # 只跑确定性证明
//	go run ./cmd/reconcile matrix            # 只跑四组矩阵
//	go run ./cmd/reconcile all --out artifacts
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"gosvc/internal/reconcile"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "reconcile 运行失败:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "all"
	if len(args) > 0 && !startsWithDash(args[0]) {
		cmd = args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet("reconcile-"+cmd, flag.ContinueOnError)
	outDir := fs.String("out", "artifacts", "产物输出目录")
	duration := fs.Duration("duration", 4*time.Second, "每个分组的写入持续时长")
	if err := fs.Parse(args); err != nil {
		return err
	}

	switch cmd {
	case "proof":
		p := reconcile.RunProof()
		printProof(p)
		if !p.Pass {
			return fmt.Errorf("证明断言存在失败")
		}
	case "matrix":
		cfg := reconcile.DefaultConfig()
		cfg.CellDuration = *duration
		m := reconcile.RunMatrix(cfg)
		printMatrix(m)
		if err := reconcile.WriteArtifacts(*outDir, reconcile.RunProof(), m); err != nil {
			return err
		}
		fmt.Printf("\n产物已写入 %s/\n", *outDir)
		if !m.Pass {
			return fmt.Errorf("矩阵核对存在偏差")
		}
	case "all", "":
		p := reconcile.RunProof()
		printProof(p)
		cfg := reconcile.DefaultConfig()
		cfg.CellDuration = *duration
		m := reconcile.RunMatrix(cfg)
		printMatrix(m)
		if err := reconcile.WriteArtifacts(*outDir, p, m); err != nil {
			return err
		}
		fmt.Printf("\n产物已写入 %s/（snapshot-proof.json、reconcile-matrix.json/.csv、reconcile-query-set.json、reconcile-report.md）\n", *outDir)
		if !p.Pass || !m.Pass {
			return fmt.Errorf("存在未通过的断言/核对")
		}
	default:
		return fmt.Errorf("未知子命令 %q（可选 proof|matrix|all）", cmd)
	}
	return nil
}

func startsWithDash(s string) bool {
	return len(s) > 0 && s[0] == '-'
}

func printProof(p *reconcile.ProofResult) {
	fmt.Println("================ 确定性快照证明 ================")
	i := p.Incident
	fmt.Printf("[事故复刻] 列表=%d@CSN%d  中间提交=%d  导出=%d@CSN%d  差异=%d 台账=%d  差三笔=%v\n",
		i.ListCount, i.ListSnapCSN, i.CommitsBetweenReads, i.ExportCount, i.ExportSnapCSN,
		i.ObservedGap, i.LedgerDelta, i.ReproducedThree)
	c := p.Contrast
	fmt.Printf("[RC vs RR] 区间提交 K=%d\n", c.K)
	fmt.Printf("  RR: %d@%d -> %d@%d (delta=%d)\n", c.RRBefore, c.RRSnapBefore, c.RRAfter, c.RRSnapAfter, c.RRDelta)
	fmt.Printf("  RC: %d@%d -> %d@%d (delta=%d)\n", c.RCBefore, c.RCSnapBefore, c.RCAfter, c.RCSnapAfter, c.RCDelta)
	fmt.Printf("  跨级别快照差=%d  台账区间笔数=%d\n", c.CrossLevelGap, c.LedgerDelta)
	d := p.SetDemo
	fmt.Printf("[查询集合] RC 散布=%d 头条差=%d；RR 钉住 散布=%d 头条差=%d @CSN%d\n",
		d.RCSpread, d.RCHeadlineDiff, d.RRPinnedSpread, d.RRPinnedHeadline, d.RRPinnedCSN)
	for _, a := range p.Assertions {
		mark := "PASS"
		if !a.Pass {
			mark = "FAIL"
		}
		fmt.Printf("  [%s] %s (want %s, got %s)\n", mark, a.Name, a.Want, a.Got)
	}
	fmt.Printf("证明总判定: %v（%d 条断言）\n", p.Pass, len(p.Assertions))
}

func printMatrix(m *reconcile.MatrixResult) {
	fmt.Println("\n================ 四组并发矩阵（差异笔数 vs 对账记录）================")
	fmt.Printf("%-4s %-8s %-16s %-6s %-8s %-14s %-12s %-8s\n", "组", "速率/s", "隔离", "轮次", "写入提交", "观测差 min/med/max", "核对不符", "最大偏差")
	for _, c := range m.Cells {
		fmt.Printf("G%-3d %-8.0f %-16s %-6d %-8d %-14s %-12d %-8d\n",
			c.Cell+1, c.RatePerSec, c.Isolation, c.Episodes, c.WriterCommits,
			fmt.Sprintf("%d/%s/%d", c.DiffMin, fmtMedianSafe(c.DiffMedian), c.DiffMax),
			c.MismatchEpisodes, c.MaxAbsDeviation)
	}
	fmt.Printf("核对不一致明细条数: %d；RR 钉住坏轮: ", len(m.Mismatches))
	bad := 0
	for _, c := range m.Cells {
		bad += c.PinnedBadRounds
	}
	fmt.Printf("%d；矩阵总判定: %v\n", bad, m.Pass)
	for _, f := range m.DriftFindings {
		fmt.Printf("  快照散布 G%d %.0f/s %s: 散布轮次 %d/%d 最大偏差 %d 笔 平均 %.2f；导出内部漂移 %d 轮/最大 %d\n",
			f.Cell+1, f.RatePerSec, f.Isolation, f.RoundsWithDrift, f.TotalRounds,
			f.MaxDeviation, f.AvgDeviation, f.ExportDriftRounds, f.MaxExportDrift)
	}
}

func fmtMedianSafe(x float64) string {
	if x == float64(int64(x)) {
		return fmt.Sprintf("%d", int64(x))
	}
	return fmt.Sprintf("%.1f", x)
}
