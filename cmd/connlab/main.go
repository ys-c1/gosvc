// Command connlab 运行"事务内远程调用占满连接池"的完整实验：
// 时间恒等式证明、M 集合分类、四组耗时 × 池 20 的仿真对账、
// 移出事务的连接释放与原子性缺口/补偿。
//
// 用法：
//
//	go run ./cmd/connlab [-out artifacts/data]
//
// 产物（reconciliation.json / timeline.json / *_curves.csv / exceptions.csv）
// 供 scripts/plot_pool_curves.py 画监控曲线，数字与报告同源。
package main

import (
	"flag"
	"fmt"
	"os"
	"text/tabwriter"

	"gosvc/internal/connlab"
)

func main() {
	out := flag.String("out", "artifacts/data", "实验数据输出目录")
	flag.Parse()

	cfg := connlab.DefaultStudyConfig()
	st, err := connlab.RunStudy(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connlab 运行失败:", err)
		os.Exit(1)
	}
	if err := connlab.WriteArtifacts(*out, st); err != nil {
		fmt.Fprintln(os.Stderr, "写产物失败:", err)
		os.Exit(1)
	}

	fmt.Println("=== 1) 持连时间恒等式（虚拟时钟精确记账）===")
	p := st.Proof
	c := p.Canonical
	fmt.Printf("标准事务: 持连 T_hold=%dms = 本地 SQL %dms + 远程之和 %dms  (恒等式=%v)\n",
		c.HoldMS(), c.LocalMS(), c.RemoteMS(), p.HoldIdentity)
	fmt.Printf("远程耗时占持连时间 %.2f%%; 零本地口径下 T_hold 严格等于远程之和 %dms\n",
		p.RemoteSharePct, p.ExactRemoteSumMS)
	fmt.Printf("移出 M={%s} 后: 事务前远程 %dms 不持连接, 连接持有从 %dms 降到 %dms (释放 %dms/请求)\n",
		moveNames(st), p.MovedRemoteOutsideMS, c.HoldMS(), p.MovedConn.HoldMS(), p.HoldReductionMS)

	fmt.Println("\n=== 2) 必须移出事务的集合 M = 只读 ∧ 可补偿 ===")
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "组\t调用\t耗时\t只读\t可补偿\t∈M")
	for _, g := range st.Groups {
		fmt.Fprintf(w, "%s\t%s\t%dms\t%v\t%v\t%v\n",
			g.Group, g.Call, g.DurationMS, g.ReadOnly, g.Compensable, g.InMoveSet)
	}
	w.Flush()
	fmt.Println("M =", moveNames(st))

	fmt.Println("\n=== 3) 四组远程耗时 vs 池大小 20（峰值 λ=30 req/s，Little N=λ·d）===")
	w = tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "组\t调用\t耗时\tLittle需求\t需求/池\t监控平台桶均\t曲线桶峰\t峰值排队\t模型-监控偏差")
	for _, g := range st.Groups {
		flag := "否"
		if g.OverPool {
			flag = "是!!"
		}
		fmt.Fprintf(w, "%s\t%s\t%dms\t%.2f\t%.1f%%\t%.2f\t%d\t%d\t%+.1f%%\t%s\n",
			g.Group, g.Call, g.DurationMS, g.LittlePeakBusy, g.LittleRatioPct,
			g.SimPlateauBusyAvg, g.SimPeakBucketMax, g.PeakQueueMax, g.DevModelMonitorPct, flag)
	}
	w.Flush()
	fmt.Println("\n临界到达率 λ_crit = P/d:")
	for _, x := range st.Crossover {
		mark := ""
		if x.Crossed {
			mark = "  <-- 峰值 30 已越过"
		}
		fmt.Printf("  %s %-26s d=%3dms  λ_crit=%6.1f req/s (峰值 %.0f)%s\n",
			x.Group, x.Call, x.DurationMS, x.CritRatePerS, x.PeakRate, mark)
	}

	fmt.Println("\n=== 4) 三种架构的全链路监控（30min 晚高峰曲线）===")
	w = tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "架构\t持连\tLittle峰值\t需求/池\t监控平台均\t曲线桶峰\t最大排队\tP99等待")
	for _, a := range st.Architectures {
		fmt.Fprintf(w, "%s\t%dms\t%.2f\t%.1f%%\t%.2f\t%d\t%d\t%.0fms\n",
			a.Mode, a.HoldMS, a.LittlePeakBusy, a.LittleRatioPct,
			a.SimPlateauBusyAvg, a.SimPeakBucketMax, a.MaxQueueDrain, a.WaitP99MS)
	}
	w.Flush()

	fmt.Println("\n=== 5) 原子性实验 ===")
	for _, a := range st.Atomicity {
		fmt.Printf("- %s: 一致=%v 回滚=%v 补偿=%v\n", a.Scenario, a.Consistent, a.DBRollback, a.Compensated)
		if a.Gap != "" {
			fmt.Printf("    缺口: %s\n", a.Gap)
		}
	}

	fmt.Println("\n=== 6) 超标清单（耗时 / 调用 / 占比偏差）===")
	if len(st.Exceptions) == 0 {
		fmt.Println("无超标组")
	}
	for _, e := range st.Exceptions {
		fmt.Printf("* [%s] %s(%s) 耗时 %dms\n", e.Group, e.Call, e.Zh, e.DurationMS)
		fmt.Printf("  理论需求 %.2f 连接 = 池容 %.1f%%(超池 %.1f%%); 监控占比 平台均 %.1f%% / 最高桶均 %.1f%% / 桶内尖峰 %.1f%%\n",
			e.NeedConnections, e.DemandPoolRatioPct, e.RelativeOverPoolPct,
			e.MonitorPlateauAvgRatioPct, e.MonitorPeakAvgRatioPct, e.MonitorPeakMaxRatioPct)
		fmt.Printf("  占比偏差: 监控桶峰 vs 80%%水位 = %+.1fpp; 需求占比 vs 80%%水位 = %+.1fpp; 模型-平台对账缺口 %.2f 连接(转入排队, 峰值队列 %d)\n",
			e.RatioDevVsWatermarkPP, e.DemandDevVsWatermarkPP,
			e.ModelMonitorGapConnections, e.PeakQueueMax)
	}

	fmt.Printf("\n产物已写入 %s/ (reconciliation.json, timeline.json, group_curves.csv, arch_curves.csv, exceptions.csv)\n", *out)
	fmt.Println("画图: python3 -I scripts/plot_pool_curves.py --data", *out, "--out artifacts/charts")
}

func moveNames(st *connlab.Study) string {
	names := ""
	for i, c := range st.MoveSet {
		if i > 0 {
			names += ","
		}
		names += c.Group + "(" + c.Name + ")"
	}
	return names
}
