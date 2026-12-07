// auditcheck 是审计序号方案的可运行核对工具：
//
//	go run ./cmd/auditcheck sim    跑默认仿真，对照两版方案的错序条数/占比
//	go run ./cmd/auditcheck grid   扫描时钟分辨率/并发突发/抖动参数
//	go run ./cmd/auditcheck export 把仿真逐行数据导出成两份 CSV（带序号/不带序号）
//	go run ./cmd/auditcheck check <csv>  对真实导出文件核对缺序号与不可定序行数
//
// 全部确定性输出，便于复现与对账留档。
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gosvc/internal/audit"
)

func main() {
	cmd := "sim"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "sim":
		runSim()
	case "grid":
		runGrid()
	case "export":
		runExport()
	case "check":
		if len(os.Args) < 3 {
			fail("用法：auditcheck check <csv>")
		}
		runCheck(os.Args[2])
	default:
		fail("未知子命令：" + cmd)
	}
}

func runSim() {
	rep := audit.Compare(audit.DefaultSimConfig())
	printReport("默认画像（200 实体 × 120 事件，±1ms 时钟抖动）", rep)
}

func runGrid() {
	jitters := []int64{1, 2, 5, 10}
	bursts := []int{1, 4, 8, 16}
	ticks := []time.Duration{time.Millisecond, time.Microsecond}

	fmt.Printf("%-8s %-8s %-10s %-12s %-12s %-12s\n",
		"抖动tick", "突发", "时钟", "逆序对", "对占比", "受影响行占比")
	for _, tick := range ticks {
		for _, j := range jitters {
			for _, b := range bursts {
				cfg := audit.DefaultSimConfig()
				cfg.JitterTicks = j
				cfg.Burst = b
				cfg.Tick = tick
				rep := audit.Compare(cfg)
				fmt.Printf("%-8d %-8d %-10s %-12d %-11.2f%% %-11.2f%%\n",
					j, b, tick.String(),
					rep.NoSeq.InversionPairs,
					100*rep.NoSeq.PairRate,
					100*rep.NoSeq.RowRate)
			}
		}
	}
}

func runExport() {
	dir := "artifacts/audit-evidence"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(err.Error())
	}
	cfg := audit.DefaultSimConfig()
	rows := audit.Simulate(cfg)
	noSeq := filepath.Join(dir, "audit_noseq.csv")
	withSeq := filepath.Join(dir, "audit_seq.csv")
	if err := audit.WriteSimCSV(noSeq, rows, false); err != nil {
		fail(err.Error())
	}
	if err := audit.WriteSimCSV(withSeq, rows, true); err != nil {
		fail(err.Error())
	}
	rep := audit.Compare(cfg)
	fmt.Printf("已导出：\n  %s（不带序号，现状）\n  %s（带单调序号，本方案）\n", noSeq, withSeq)
	printReport("同一份仿真数据两版对照", rep)
}

func runCheck(path string) {
	rows, hasSeqCol, err := audit.LoadCSV(path)
	if err != nil {
		fail(err.Error())
	}
	missing, amb := 0, audit.CountAmbiguous(rows)
	for _, r := range rows {
		if !r.HasSeq {
			missing++
		}
	}
	fmt.Printf("文件：%s\n总行数：%d（seq 列存在=%v）\n缺序号行：%d\n",
		path, len(rows), hasSeqCol, missing)
	fmt.Printf("其中同实体同时间戳、无法定序的行：%d（%.2f%%）\n",
		amb, pct(amb, len(rows)))
	if missing == 0 {
		fmt.Println("全部记录带单调序号，可按 (entity_type, entity_id, seq) 对账排序。")
	}
}

func printReport(title string, rep audit.DisorderReport) {
	fmt.Println(title)
	fmt.Printf("总行数：%d，实体数：%d\n", rep.TotalRows, rep.Entities)
	n := rep.NoSeq
	fmt.Printf("不带序号：逆序对 %d/%d（%.2f%%），受影响行 %d/%d（%.2f%%）\n",
		n.InversionPairs, n.TotalPairs, 100*n.PairRate,
		n.AffectedRows, rep.TotalRows, 100*n.RowRate)
	w := rep.WithSeq
	fmt.Printf("带单调序号：逆序对 %d，受影响行 %d（%.2f%%）\n",
		w.InversionPairs, w.AffectedRows, 100*w.RowRate)
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return 100 * float64(a) / float64(b)
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(1)
}
