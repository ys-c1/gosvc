package retry

import (
	"math"
	"sort"
	"time"
)

// Percentile 返回升序 xs 的 p 分位值（p∈[0,1]，线性插值）。空输入返回 0。
func Percentile(xs []time.Duration, p float64) time.Duration {
	if len(xs) == 0 {
		return 0
	}
	if p <= 0 {
		return xs[0]
	}
	if p >= 1 {
		return xs[len(xs)-1]
	}
	pos := p * float64(len(xs)-1)
	lo := int(math.Floor(pos))
	hi := lo + 1
	if hi >= len(xs) {
		hi = lo
	}
	w := pos - float64(lo)
	return time.Duration(float64(xs[lo])*(1-w) + float64(xs[hi])*w)
}

// Mean 返回均值。
func Mean(xs []time.Duration) time.Duration {
	if len(xs) == 0 {
		return 0
	}
	var s float64
	for _, x := range xs {
		s += float64(x)
	}
	return time.Duration(s / float64(len(xs)))
}

// Spread 返回首个与末个到达时刻之差，即这一批重试覆盖的时间跨度。
func Spread(times []time.Duration) time.Duration {
	if len(times) < 2 {
		return 0
	}
	return times[len(times)-1] - times[0]
}

type event struct {
	at   time.Duration
	kind int // -1 结束，+1 开始
}

// ConcurrencyPeak 返回半开区间 [times[i], times[i]+durs[i]) 堆叠的峰值。
// times 与 durs 必须等长。数的不是瞬时吞吐，而是"重试窗口彼此重叠"的
// 峰值堆叠数，它比瞬时并发更能暴露下游同时挨打的程度。
func ConcurrencyPeak(times, durs []time.Duration) int {
	peak, _ := concurrencyPeakAt(times, durs)
	return peak
}

func concurrencyPeakAt(times, durs []time.Duration) (int, time.Duration) {
	n := len(times)
	if n == 0 || len(durs) != n {
		return 0, 0
	}
	evs := make([]event, 0, 2*n)
	for i := 0; i < n; i++ {
		evs = append(evs, event{at: times[i], kind: +1},
			event{at: times[i] + durs[i], kind: -1})
	}
	sort.SliceStable(evs, func(i, j int) bool {
		if evs[i].at != evs[j].at {
			return evs[i].at < evs[j].at
		}
		return evs[i].kind < evs[j].kind // 同时刻先结算结束事件，区间左闭右开
	})
	cur, peak := 0, 0
	at := time.Duration(0)
	for _, e := range evs {
		cur += e.kind
		if cur > peak {
			peak = cur
			at = e.at
		}
	}
	return peak, at
}
