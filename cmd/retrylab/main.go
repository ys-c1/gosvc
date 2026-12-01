// Command retrylab 跑下游抖动下的重试时序实验并打印表格。
//
// 用法：go run ./cmd/retrylab [seq|jitter|band|grid|all]
package main

import (
	"fmt"
	"os"
	"time"

	"gosvc/internal/retry"
)

const (
	requests  = 1000
	attempts  = 3
	service   = 50 * time.Millisecond
	seed      = 20261202
	bandLimit = 2.0 // 峰值超过均匀摊开基线的两倍即警示
)

func main() {
	what := "all"
	if len(os.Args) > 1 {
		what = os.Args[1]
	}
	switch what {
	case "seq":
		printSeq()
	case "jitter":
		printJitter()
	case "band":
		printBand()
	case "grid":
		printGrid()
	case "all":
		printSeq()
		printJitter()
		printBand()
		printGrid()
	default:
		fmt.Fprintln(os.Stderr, "usage: retrylab [seq|jitter|band|grid|all]")
		os.Exit(2)
	}
}

func ms(d time.Duration) string { return fmt.Sprintf("%7.1fms", float64(d)/float64(time.Millisecond)) }

// uniformBaseline 是同一组参数下、重试在 base 内理想均匀摊开时的并发期望：
// 每秒进入下游 R/base 次，每次占用 service 时长。
func uniformBaseline(base time.Duration) float64 {
	return float64(requests) * float64(service) / float64(base)
}

func printSeq() {
	fmt.Println("== 一、退避公式的离散取值（base=200ms，jitter=0.5，u∈[0,1]）==")
	fmt.Println("delay = base*2^a + base*2^a*jitter*(2u-1)；指数项 200/400/800/1600ms，抖动项各占其一半。")
	fmt.Println()
	b := retry.New(retry.Config{Base: 200 * time.Millisecond, Jitter: 0.5}, 1)
	fmt.Printf("%-8s %-10s %-12s %-12s %-12s %s\n", "attempt", "指数项", "区间下界", "均值", "区间上界", "抖动跨度")
	for a := 0; a < 4; a++ {
		lo := b.DelayU(a, 0)
		hi := b.DelayU(a, 1)
		mean := b.DelayU(a, 0.5)
		fmt.Printf("%-8d %-10s %-12s %-12s %-12s %s\n",
			a, ms(200*time.Millisecond*time.Duration(int64(1)<<uint(a))), ms(lo), ms(mean), ms(hi), ms(hi-lo))
	}
	fmt.Println()
}

func printJitter() {
	fmt.Println("== 二、抖动幅度的两端代价 ==")
	fmt.Println("下界方向：幅度 × 指数项 = 每轮摊开的宽度，宽度小于服务时长就摊不开。")
	fmt.Println("上界方向：抖动把等待从指数项拉长到 (1+jitter) 倍，尾延迟随之上移。")
	fmt.Println()
	fmt.Println("同一基数（800ms，服务 50ms）下，幅度太小与实际摊开宽度的关系：")
	fmt.Printf("%-8s %-12s %-14s %-16s %s\n", "jitter", "首轮跨度", "覆盖服务窗数", "首轮到达标准差", "结论")
	for _, j := range []float64{0, 0.01, 0.02, 0.05, 0.1, 0.2, 0.5} {
		b := retry.New(retry.Config{Base: 800 * time.Millisecond, Jitter: j}, 1)
		span := b.JitterSpan(0)
		cov := float64(span) / float64(service)
		std := 0.0
		if j > 0 {
			// 均匀分布 [-a, a] 的标准差 = a/√3，a = jitter*base
			std = float64(j) * float64(800*time.Millisecond) / 1.7320508
		}
		verdict := "几乎未摊开"
		if cov >= 1 {
			verdict = "覆盖服务窗口"
		}
		fmt.Printf("%-8.2f %-12s %-14.2f %-16s %s\n", j, ms(span), cov, ms(time.Duration(std)), verdict)
	}
	fmt.Println()
	fmt.Println("幅度太大：同一基数（800ms）下，峰值随幅度下降、尾延迟随幅度上升，方向相反。")
	fmt.Printf("%-8s %-12s %-12s %s\n", "jitter", "首轮跨度", "峰值/基线", "P99 相对零抖动增量")
	base := 800 * time.Millisecond
	for _, j := range []float64{0.1, 0.2, 0.3, 0.5, 0.7, 1.0} {
		r := retry.RunStorm(retry.StormConfig{Requests: requests, Attempts: attempts,
			Service: service, Base: base, Jitter: j, Seed: seed})
		ratio := float64(r.Peak) / uniformBaseline(base)
		grow := float64(r.P99-r.NoJitterP99) / float64(r.NoJitterP99)
		fmt.Printf("%-8.2f %-12s %-12.2f %+.1f%%\n",
			j, ms(retry.JitterSpan(base, j, 0)), ratio, grow*100)
	}
	fmt.Println()
}

func printBand() {
	const bandTail = 0.5 // 尾延迟上界：P99 相对零抖动的增量不超过 50%
	fmt.Println("== 三、抖动幅度与并发峰值的搭配区间 ==")
	fmt.Println("下界：峰值须压到均匀摊开基线的 2 倍以内；上界：P99 相对零抖动增加不超过 50%。")
	fmt.Println("min 是满足下界的最小幅度，max 是仍满足上界的最大幅度。")
	fmt.Println()
	fmt.Printf("%-10s %-10s %-10s %-14s %-12s %-12s\n",
		"base", "min jitter", "max jitter", "可配区间", "跨度@min", "跨度@max")
	for _, base := range []time.Duration{200 * time.Millisecond, 800 * time.Millisecond, 1600 * time.Millisecond} {
		var minOK, maxOK float64 = -1, -1
		var spanMin, spanMax time.Duration
		for j := 0.0; j <= 1.0001; j += 0.01 {
			r := retry.RunStorm(retry.StormConfig{
				Requests: requests, Attempts: attempts, Service: service,
				Base: base, Jitter: j, Seed: seed,
			})
			ratio := float64(r.Peak) / uniformBaseline(base)
			tail := float64(r.P99-r.NoJitterP99) / float64(r.NoJitterP99)
			if minOK < 0 && ratio <= bandLimit {
				minOK, spanMin = j, retry.JitterSpan(base, j, 0)
			}
			if tail <= bandTail {
				maxOK, spanMax = j, retry.JitterSpan(base, j, 0)
			}
		}
		if minOK < 0 || maxOK < 0 || minOK > maxOK {
			fmt.Printf("%-10s 无可行区间（min=%.2f max=%.2f）\n", ms(base), minOK, maxOK)
			continue
		}
		fmt.Printf("%-10s %-10.2f %-10.2f %-14s %-12s %-12s\n",
			ms(base), minOK, maxOK, fmt.Sprintf("[%.2f, %.2f]", minOK, maxOK), ms(spanMin), ms(spanMax))
	}
	fmt.Println()
	fmt.Println("扫描轨迹（每档 0.05）：")
	fmt.Printf("%-10s %-8s %-10s %-10s %-10s %-12s %-10s %s\n",
		"base", "jitter", "跨度", "峰值", "峰值/基线", "P99", "尾增量", "备注")
	for _, base := range []time.Duration{200 * time.Millisecond, 800 * time.Millisecond, 1600 * time.Millisecond} {
		for _, j := range []float64{0, 0.05, 0.1, 0.15, 0.2, 0.25, 0.3, 0.35, 0.4, 0.5, 0.7, 1.0} {
			r := retry.RunStorm(retry.StormConfig{
				Requests: requests, Attempts: attempts, Service: service,
				Base: base, Jitter: j, Seed: seed,
			})
			ratio := float64(r.Peak) / uniformBaseline(base)
			tail := float64(r.P99-r.NoJitterP99) / float64(r.NoJitterP99)
			flag := ""
			if ratio > bandLimit {
				flag = "峰值超限"
			}
			if tail > bandTail {
				flag += " 尾延迟超限"
			}
			fmt.Printf("%-10s %-8.2f %-10s %-10d %-10.2f %-12s %-8.3f %s\n",
				ms(base), j, ms(retry.JitterSpan(base, j, 0)), r.Peak, ratio, ms(r.P99), tail, flag)
		}
		fmt.Println()
	}
}

func printGrid() {
	fmt.Println("== 四、四组（基数×抖动）的并发峰值与时序记录 ==")
	fmt.Println("模型：1000 个请求同时失败，各重试 3 次，每次占用下游 50ms；种子固定。")
	fmt.Println("基线 = R×service/base，即重试在 base 内均匀摊开时下游应有的并发。")
	fmt.Println()
	for _, base := range []time.Duration{200 * time.Millisecond, 800 * time.Millisecond} {
		for _, j := range []float64{0.1, 0.5} {
			r := retry.RunStorm(retry.StormConfig{
				Requests: requests, Attempts: attempts, Service: service,
				Base: base, Jitter: j, Seed: seed,
			})
			baseLine := uniformBaseline(base)
			ratio := float64(r.Peak) / baseLine
			dev := ratio - 1
			concentration := float64(r.Peak) / float64(requests)
			fmt.Printf("—— base=%s jitter=%.1f ——\n", ms(base), j)
			fmt.Printf("总重试 %d 次  峰值 %d（%.1f×基线，占比偏差 %+.1f%%，占同批请求 %.0f%%）  峰值时刻 %s  峰值构成(按 attempt) %v\n",
				r.Total, r.Peak, ratio, dev*100, concentration*100, ms(r.PeakAt), r.PeakMix)
			fmt.Printf("P50 %s  P99 %s  零抖动 P99 %s  末次重试 %s\n", ms(r.P50), ms(r.P99), ms(r.NoJitterP99), ms(r.Horizon))
			if ratio > bandLimit {
				fmt.Printf("!! 峰值超两倍：幅度=%.1f 基数=%s 占比偏差=%+.0f%%（峰值/基线=%.2f）\n",
					j, ms(base), dev*100, ratio)
			}
			fmt.Printf("%-8s %-7s %-10s %-10s %-10s %-10s %-10s %-10s %s\n",
				"attempt", "次数", "min", "p50", "p90", "p99", "max", "跨度", "直方图(等分10格)")
			for _, w := range r.Waves {
				fmt.Printf("%-8d %-7d %-10s %-10s %-10s %-10s %-10s %-10s %v\n",
					w.Attempt, w.Count, ms(w.Min), ms(w.P50), ms(w.P90), ms(w.P99), ms(w.Max), ms(w.Span), w.Hist)
			}
			fmt.Printf("时序采样（每 100ms 在飞重试数）：%v\n", r.Trace)
			fmt.Println()
		}
	}
	fmt.Println("说明：占比偏差 = 峰值/基线 − 1；基线是同一组参数在 base 内均匀摊开时的并发期望。")
	fmt.Println("同一 seed 下四个组共用同一串 u，直方图形状相同，差别只体现在跨度被拉伸。")
	fmt.Println("判断是否成堆看跨度与服务窗口的比值：跨度 40ms < 服务 50ms 时，整批窗口必然重叠，")
	fmt.Println("直方图再均匀也压不住峰值；跨度 800ms 时峰值才回落到基线附近。")
}
