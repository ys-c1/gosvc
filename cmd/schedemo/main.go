package main

import (
	"fmt"
	"strings"

	"gosvc/internal/sched"
)

func main() {
	const T int64 = 60 // 周期 1 小时 = 60 分钟
	ticks := 10

	durations := []struct {
		label string
		d     int64
	}{
		{"10 分钟", 10},
		{"1 小时", 60},
		{"1 小时 20 分", 80},
		{"2 小时", 120},
		{"3 小时（补样，演示台阶跳变）", 180},
	}

	fmt.Println("================ 1) 无拦截 Bare：重入证据（周期 T = 60 分钟） ================")
	fmt.Printf("%-22s %6s %10s %12s %14s %16s\n", "运行时长 D", "D/T", "触发数", "启动副本", "峰值在跑副本", "峰值重入副本")
	for _, c := range durations {
		st := sched.Simulate(sched.SimConfig{Period: T, Duration: c.d, Ticks: ticks, Mode: sched.Bare})
		fmt.Printf("%-22s %6.2f %10d %12d %14d %16d\n",
			c.label, float64(c.d)/float64(T), st.Ticks, st.Starts, st.PeakInflight, st.PeakInflight-1)
	}

	fmt.Println()
	fmt.Println("================ 2) D = 80 分钟（1h20m）三种处置策略对比 ================")
	guards := []sched.Guard{&sched.MutexGuard{}, sched.NewChanGuard(), &sched.AtomicGuard{}}
	for _, g := range guards {
		fmt.Printf("\n--- 互斥手段：%s ---\n", g.Name())
		skip := sched.Simulate(sched.SimConfig{Period: T, Duration: 80, Ticks: ticks, Mode: sched.Skip, Guard: g})
		queue := sched.Simulate(sched.SimConfig{Period: T, Duration: 80, Ticks: ticks, Mode: sched.Queue, Guard: g})
		fmt.Printf("  Skip ：峰值副本=%d 重入=%d 丢弃触发=%d 实际启动=%d（挡重入，但丢触发）\n",
			skip.PeakInflight, skip.Reentries, skip.Drops, skip.Starts)
		fmt.Printf("  Queue：峰值副本=%d 重入=%d 丢弃触发=%d 峰值排队=%d（挡重入、不丢触发，但积压）\n",
			queue.PeakInflight, queue.Reentries, queue.Drops, queue.PeakQueued)
	}

	fmt.Println()
	fmt.Println("================ 3) 任务日志抽检（Bare，D = 80 分钟） ================")
	bare := sched.Simulate(sched.SimConfig{Period: T, Duration: 80, Ticks: ticks, Mode: sched.Bare})
	fmt.Println(renderRecs(bare.SortedRecs(), 5))

	fmt.Println()
	fmt.Println("================ 4) 任务日志抽检（Skip，sync.Mutex，D = 80 分钟） ================")
	skip := sched.Simulate(sched.SimConfig{Period: T, Duration: 80, Ticks: ticks, Mode: sched.Skip, Guard: &sched.MutexGuard{}})
	fmt.Println(renderRecs(skip.SortedRecs(), 8))

	fmt.Println()
	fmt.Println("================ 5) 任务日志抽检（Queue，channel，D = 80 分钟） ================")
	queue := sched.Simulate(sched.SimConfig{Period: T, Duration: 80, Ticks: ticks, Mode: sched.Queue, Guard: sched.NewChanGuard()})
	fmt.Println(renderRecs(queue.SortedRecs(), 12))
}

// renderRecs 打印前 n 条运行日志，时间单位为分钟，触发点为 seq*60。
func renderRecs(recs []sched.Rec, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%4s %8s %8s %-10s %-10s %-10s %s\n", "序号", "开始", "结束", "重入", "丢弃", "排队", "手段")
	if n > len(recs) {
		n = len(recs)
	}
	for _, r := range recs[:n] {
		guard := r.Guard
		if guard == "" {
			guard = "-"
		}
		fmt.Fprintf(&b, "%4d %8d %8d %-10v %-10v %-10v %s\n",
			r.Seq, r.StartAt, r.EndAt, r.Reentry, r.Dropped, r.Queued, guard)
	}
	return b.String()
}
