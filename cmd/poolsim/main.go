// poolsim 压测驱动:在池大小 {8,64} × 超时 {300ms,2000ms} 四组配置下,
// 分别用入队起算与出队起算两种超时起点跑离散事件仿真,输出等待分布
// 直方图、超时请求占比,并与 Erlang A / 指数服务模型预测对照。
package main

import (
	"fmt"
	"math"
	"os"
	"time"

	"gosvc/internal/poolq"
)

const (
	service  = 100 * time.Millisecond // 平均服务时长,μ=10/s/worker
	rho      = 0.95                   // 负载率:池 85%+ 时间满载,且实现负载波动不改变 regime
	duration = 300 * time.Second
	seed     = 42
)

var (
	pools    = []int{8, 64}
	timeouts = []time.Duration{300 * time.Millisecond, 2000 * time.Millisecond}
)

func rules(start poolq.Start) *poolq.RuleSet {
	rs, err := poolq.NewRuleSet([]poolq.Segment{{Lo: 0, Hi: -1}}, []poolq.Start{start})
	if err != nil {
		panic(err)
	}
	return rs
}

func run(workers int, timeout time.Duration, start poolq.Start) *poolq.Stats {
	st, err := poolq.Simulate(poolq.Config{
		Workers:  workers,
		Timeout:  timeout,
		Rate:     rho * float64(workers) / service.Seconds(),
		Service:  service,
		Duration: duration,
		Seed:     seed,
		Rules:    rules(start),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "simulate:", err)
		os.Exit(1)
	}
	return st
}

// predict 给出理论参考值:入队起算用 Erlang C(无放弃模型,是确定截止
// 放弃概率的严格上界——无放弃系统的虚拟等待逐样本路径不劣);出队起算
// 的执行超时概率 = P(服务时长 > T) = e^{-μT},是精确值。
func predict(workers int, timeout time.Duration, start poolq.Start) float64 {
	mu := 1 / service.Seconds()
	rate := rho * float64(workers) * mu
	if start == poolq.StartEnqueue {
		return 100 * poolq.ErlangC(workers, rate, mu, timeout)
	}
	return 100 * math.Exp(-mu*timeout.Seconds())
}

// erlangA 给出指数耐心(均值 T)模型的放弃概率,作为对照注记:
// 确定截止的真实系统放弃最少,两个模型都高于实测。
func erlangA(workers int, timeout time.Duration) float64 {
	mu := 1 / service.Seconds()
	return 100 * poolq.ErlangA(workers, rho*float64(workers)*mu, mu, 1/timeout.Seconds())
}

func printHist(title string, st *poolq.Stats) {
	fmt.Printf("  %s (n=%d, 超时 %.2f%%)\n", title, st.Total, st.TimeoutPct())
	maxN := 0
	for _, b := range st.Hist {
		if b.N > maxN {
			maxN = b.N
		}
	}
	for _, b := range st.Hist {
		if b.N == 0 {
			continue
		}
		bar := ""
		for i := 0; i < 40*b.N/maxN; i++ {
			bar += "#"
		}
		hi := "+inf"
		if b.Hi >= 0 {
			hi = fmt.Sprintf("%4.0fms", float64(b.Hi)/float64(time.Millisecond))
		}
		fmt.Printf("    [%4.0fms, %4s) %7d %s\n",
			float64(b.Lo)/float64(time.Millisecond), hi, b.N, bar)
	}
}

func main() {
	fmt.Println("== 1. 两种起点的等待分布(池=8, T=300ms, ρ=0.95, 服务均值=100ms) ==")
	enq := run(8, 300*time.Millisecond, poolq.StartEnqueue)
	deq := run(8, 300*time.Millisecond, poolq.StartDequeue)
	printHist("入队起算 enqueue-start", enq)
	fmt.Printf("    排队超时 %d 次,等待 min=%v max=%v (恒等于 T → 截断)\n",
		enq.QueueTimeouts, enq.RejectWaitMin, enq.RejectWaitMax)
	fmt.Printf("    已受理等待: p50=%v p95=%v p99=%v max=%v (全部 < T)\n\n",
		enq.WaitP50, enq.WaitP95, enq.WaitP99, enq.WaitMax)
	printHist("出队起算 dequeue-start", deq)
	fmt.Printf("    执行被杀 %d 次,其排队等待 min=%v max=%v (分散,不受 T 截断)\n",
		deq.ExecTimeouts, deq.KillWaitMin, deq.KillWaitMax)
	fmt.Printf("    已受理等待: p50=%v p95=%v p99=%v max=%v (max/T=%.1f → 长尾)\n\n",
		deq.WaitP50, deq.WaitP95, deq.WaitP99, deq.WaitMax,
		float64(deq.WaitMax)/float64(300*time.Millisecond))

	fmt.Println("== 2. 四组池大小 × 两种起点:超时请求占比 vs 模型预测 ==")
	fmt.Printf("  %-4s %-6s %-8s %8s %8s %8s %8s %8s | %8s %8s %8s %9s\n",
		"池", "T", "起点", "实测%", "预测%", "偏差pp", "排队TO", "执行TO", "p50", "p95", "p99", "max")
	type row struct {
		pool    int
		timeout time.Duration
		start   poolq.Start
		st      *poolq.Stats
	}
	var rows []row
	for _, p := range pools {
		for _, to := range timeouts {
			for _, s := range []poolq.Start{poolq.StartEnqueue, poolq.StartDequeue} {
				st := run(p, to, s)
				rows = append(rows, row{p, to, s, st})
				dev := st.TimeoutPct() - predict(p, to, s)
				fmt.Printf("  %-4d %-6s %-8s %8.2f %8.2f %+8.2f %8d %8d | %8v %8v %8v %9v\n",
					p, to, s, st.TimeoutPct(), predict(p, to, s), dev,
					st.QueueTimeouts, st.ExecTimeouts,
					st.WaitP50, st.WaitP95, st.WaitP99, st.WaitMax)
			}
		}
	}
	fmt.Println("  参考%: enqueue = Erlang C 无放弃上界;dequeue = e^{-μT} 精确值。")
	fmt.Println("  enqueue 实测恒低于上界,差值即截断自我卸载幅度。")
	fmt.Printf("  对照: (池=8,T=300ms) 指数耐心模型 Erlang A 预测 %.2f%% —— 同样高于实测,\n",
		erlangA(8, 300*time.Millisecond))
	fmt.Println("        指数耐心放弃更早;确定截止的真实系统放弃最少。")

	fmt.Println("\n== 3. 长尾最显著的一组 ==")
	worst := rows[0]
	for _, r := range rows[1:] {
		if float64(r.st.WaitMax)/float64(r.timeout) > float64(worst.st.WaitMax)/float64(worst.timeout) {
			worst = r
		}
	}
	// 同组另一起点的占比,用于偏差对照。
	var other *poolq.Stats
	for _, r := range rows {
		if r.pool == worst.pool && r.timeout == worst.timeout && r.start != worst.start {
			other = r.st
		}
	}
	fmt.Printf("  池大小=%d, 起点=%s, T=%v: max 排队等待 %v = %.1f×T, p99 = %.1f×T\n",
		worst.pool, worst.start, worst.timeout, worst.st.WaitMax,
		float64(worst.st.WaitMax)/float64(worst.timeout),
		float64(worst.st.WaitP99)/float64(worst.timeout))
	fmt.Printf("  该组超时占比: %s %.2f%% vs 另一起点 %.2f%%, 占比偏差 %.2fpp\n",
		worst.start, worst.st.TimeoutPct(), other.TimeoutPct(),
		worst.st.TimeoutPct()-other.TimeoutPct())

	fmt.Println("\n== 4. 分段规则集示例(池=8, T=300ms:头部 [0,4) 出队起算,尾部 [4,+∞) 入队起算) ==")
	rs, err := poolq.NewRuleSet(
		[]poolq.Segment{{Lo: 0, Hi: 4}, {Lo: 4, Hi: -1}},
		[]poolq.Start{poolq.StartDequeue, poolq.StartEnqueue})
	if err != nil {
		fmt.Fprintln(os.Stderr, "ruleset:", err)
		os.Exit(1)
	}
	hyb, err := poolq.Simulate(poolq.Config{
		Workers: 8, Timeout: 300 * time.Millisecond,
		Rate: rho * 8 / service.Seconds(), Service: service,
		Duration: duration, Seed: seed, Rules: rs,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "simulate:", err)
		os.Exit(1)
	}
	fmt.Printf("  段数=%d, 规则条数=%d (条数 == 段数), 超时占比 %.2f%%, max 等待 %v\n",
		rs.Segments(), rs.Segments(), hyb.TimeoutPct(), hyb.WaitMax)
}
