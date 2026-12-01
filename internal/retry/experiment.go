package retry

import (
	"sort"
	"time"
)

// StormConfig 是一次下游抖动压测的参数。
//
// 模型：Requests 个请求在 t=0 同时失败，各自最多重试 Attempts 次；
// 每次重试先等待退避，再占用下游 Service 时长后被拒，最后一次重试计为完成。
// 并发峰值数的是这些重试窗口 [到达, 到达+Service) 的最大重叠数。
type StormConfig struct {
	Requests int
	Attempts int
	Service  time.Duration
	Base     time.Duration
	Jitter   float64
	Seed     int64
}

// Wave 是一次重试的到达时序摘要。
type Wave struct {
	Attempt int
	Count   int
	Min     time.Duration
	P50     time.Duration
	P90     time.Duration
	P99     time.Duration
	Max     time.Duration
	Span    time.Duration
	Peak    int   // 只看本轮窗口时的并发峰值
	Hist    []int // 从 Min 到 Max 等分 histBins 格
}

const histBins = 10

// TraceBucket 是时序记录的粗粒度；细粒度采样保证 50ms 的服务窗口一定被采到。
const (
	TraceBucket = 100 * time.Millisecond
	traceGrid   = 5 * time.Millisecond
)

// StormResult 是一次压测的结果。
type StormResult struct {
	Config      StormConfig
	Total       int           // 总重试次数
	Peak        int           // 并发峰值
	PeakAt      time.Duration // 峰值首次出现的时刻
	PeakMix     []int         // 峰值时刻在飞的重试按 attempt 计数
	Waves       []Wave        // 每个 attempt 的到达时序
	Trace       []int         // 每 TraceStep 采一次的在飞重试数
	P50         time.Duration // 单请求全部重试完成的 p50
	P99         time.Duration // 单请求全部重试完成的 p99
	Horizon     time.Duration // 最后一个重试完成时刻
	NoJitterP99 time.Duration // 同参数但零抖动时的 P99（仅顶层计算）
}

// RunStorm 跑一次压测；同一 Config 完全可复现。
func RunStorm(c StormConfig) StormResult {
	res := runStorm(c)
	noJ := c
	noJ.Jitter = 0
	res.NoJitterP99 = runStorm(noJ).P99
	return res
}

// SimulateWave 不重试、不等待，只按现有退避器为 count 个同时到达的失败请求
// 生成各轮重试的到达时刻（返回第 0 轮，即第一次重试的时间偏移）。
// 它按请求主序（先请求 0 的全部轮次，再请求 1）消耗随机数，因此同一 seed 下
// 对任何 jitter 都给出同一串 u，便于四组之间做受控对照。
func SimulateWave(b *Backoff, count, attempts int) [][]time.Duration {
	per := make([][]time.Duration, attempts)
	for i := 0; i < count; i++ {
		t := time.Duration(0)
		for a := 0; a < attempts; a++ {
			t += b.Delay(a)
			per[a] = append(per[a], t)
		}
	}
	return per
}

func runStorm(c StormConfig) StormResult {
	if c.Requests <= 0 {
		c.Requests = 1
	}
	if c.Attempts <= 0 {
		c.Attempts = 1
	}
	b := New(Config{Base: c.Base, Jitter: c.Jitter}, c.Seed)

	perWave := make([][]time.Duration, c.Attempts)
	times := make([]time.Duration, 0, c.Requests*c.Attempts)
	attemptOf := make([]int, 0, c.Requests*c.Attempts)
	completions := make([]time.Duration, 0, c.Requests)
	for r := 0; r < c.Requests; r++ {
		t := time.Duration(0)
		for a := 0; a < c.Attempts; a++ {
			t += b.Delay(a)
			times = append(times, t)
			attemptOf = append(attemptOf, a)
			perWave[a] = append(perWave[a], t)
			t += c.Service // 本次尝试占用下游后被拒
		}
		completions = append(completions, t)
	}

	durs := make([]time.Duration, len(times))
	for i := range durs {
		durs[i] = c.Service
	}
	peak, peakAt := concurrencyPeakAt(times, durs)

	mix := make([]int, c.Attempts)
	for i, t := range times {
		if t <= peakAt && peakAt < t+c.Service {
			mix[attemptOf[i]]++
		}
	}

	sort.Slice(completions, func(i, j int) bool { return completions[i] < completions[j] })
	horizon := completions[len(completions)-1]
	return StormResult{
		Config:  c,
		Total:   len(times),
		Peak:    peak,
		PeakAt:  peakAt,
		PeakMix: mix,
		Waves:   waveStats(perWave, c.Service),
		Trace:   concurrencyTrace(times, durs, horizon),
		P50:     Percentile(completions, 0.50),
		P99:     Percentile(completions, 0.99),
		Horizon: horizon,
	}
}

// concurrencyTrace 每 TraceBucket 输出一格，格内取细采样（traceGrid）的最大在飞数。
// 结尾补一个 0 便于看回落。格内取最大值而不是点采样，避免 50ms 的窗口落在采样点之间被漏计。
func concurrencyTrace(times, durs []time.Duration, horizon time.Duration) []int {
	if len(times) == 0 {
		return nil
	}
	out := make([]int, 0, int(horizon/TraceBucket)+2)
	bucketPeak := 0
	for at := time.Duration(0); at <= horizon; at += traceGrid {
		n := 0
		for i := range times {
			if times[i] <= at && at < times[i]+durs[i] {
				n++
			}
		}
		if n > bucketPeak {
			bucketPeak = n
		}
		if (at+traceGrid)%TraceBucket == 0 {
			out = append(out, bucketPeak)
			bucketPeak = 0
		}
	}
	if bucketPeak > 0 {
		out = append(out, bucketPeak)
	}
	return append(out, 0)
}

func waveStats(perWave [][]time.Duration, service time.Duration) []Wave {
	out := make([]Wave, len(perWave))
	for a, src := range perWave {
		ts := append([]time.Duration(nil), src...)
		sort.Slice(ts, func(i, j int) bool { return ts[i] < ts[j] })
		durs := make([]time.Duration, len(ts))
		for i := range durs {
			durs[i] = service
		}
		w := Wave{
			Attempt: a,
			Count:   len(ts),
			Min:     ts[0],
			P50:     Percentile(ts, 0.50),
			P90:     Percentile(ts, 0.90),
			P99:     Percentile(ts, 0.99),
			Max:     ts[len(ts)-1],
			Span:    ts[len(ts)-1] - ts[0],
			Peak:    ConcurrencyPeak(append([]time.Duration(nil), ts...), durs),
			Hist:    make([]int, histBins),
		}
		width := w.Span
		if width <= 0 {
			width = 1
		}
		for _, t := range ts {
			idx := int(int64(t-w.Min) * histBins / int64(width))
			if idx >= histBins {
				idx = histBins - 1
			}
			w.Hist[idx]++
		}
		out[a] = w
	}
	return out
}
