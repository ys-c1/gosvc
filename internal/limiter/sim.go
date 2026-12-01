package limiter

import (
	"sort"
	"time"
)

// Workload 生成 [epoch, epoch+horizon] 内的请求到达时间（升序）。
type Workload func(epoch time.Time, horizon time.Duration, spec Spec) []time.Time

// Limiter 是限流器的最小接口，Fixed 与 Sliding 都满足。
type Limiter interface {
	Allow(now time.Time) bool
}

// BoundaryBurst 在每个窗口边界 C 两侧各发 perSide 个请求，均匀落在
// [C-width, C) 与 [C, C+width) 内。它模拟“客户端对齐边界、在边界附近集中
// 打请求”的流量，是固定窗口最坏情况的构造。
func BoundaryBurst(perSide int, width time.Duration) Workload {
	return func(epoch time.Time, horizon time.Duration, spec Spec) []time.Time {
		var out []time.Time
		for k := 1; ; k++ {
			c := epoch.Add(time.Duration(k) * spec.Window)
			if c.After(epoch.Add(horizon)) {
				break
			}
			for i := 0; i < perSide; i++ {
				out = append(out, c.Add(-width+time.Duration(int64(width)*int64(i)/int64(perSide))))
			}
			for i := 0; i < perSide; i++ {
				out = append(out, c.Add(time.Duration(int64(width)*int64(i)/int64(perSide))))
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
		return out
	}
}

// Uniform 以固定间隔 rate 个/秒均匀到达。
func Uniform(rate float64) Workload {
	return func(epoch time.Time, horizon time.Duration, _ Spec) []time.Time {
		step := time.Duration(float64(time.Second) / rate)
		var out []time.Time
		for t := epoch; t.Before(epoch.Add(horizon)); t = t.Add(step) {
			out = append(out, t)
		}
		return out
	}
}

// Simulate 把到达序列喂给限流器，返回被放行的时间戳。
func Simulate(l Limiter, arrivals []time.Time) []time.Time {
	out := make([]time.Time, 0, len(arrivals))
	for _, t := range arrivals {
		if l.Allow(t) {
			out = append(out, t)
		}
	}
	return out
}

// MaxInSpan 返回任意长度为 span 的半开区间 [t, t+span) 内的最大放行数。
// 左端点取在某次放行时刻即可达到最大，所以两指针一遍扫完。
func MaxInSpan(allowed []time.Time, span time.Duration) (peak int, start time.Time) {
	j := 0
	for i := range allowed {
		if j < i {
			j = i
		}
		for j < len(allowed) && allowed[j].Sub(allowed[i]) < span {
			j++
		}
		if j-i > peak {
			peak = j - i
			start = allowed[i]
		}
	}
	return peak, start
}

// CountIn 返回半开区间 [from, to) 内的放行数。
func CountIn(allowed []time.Time, from, to time.Time) int {
	i := sort.Search(len(allowed), func(i int) bool { return !allowed[i].Before(from) })
	j := sort.Search(len(allowed), func(i int) bool { return !allowed[i].Before(to) })
	if j < i {
		return 0
	}
	return j - i
}

// GridCounts 把 [from, from+cell*n) 按 cell 切片，返回每片放行数。
func GridCounts(allowed []time.Time, from time.Time, n int, cell time.Duration) []int {
	out := make([]int, n)
	for i := 0; i < n; i++ {
		out[i] = CountIn(allowed, from.Add(time.Duration(i)*cell), from.Add(time.Duration(i+1)*cell))
	}
	return out
}
