package obs

import (
	"sort"
	"time"
)

// Source 是日志里的一个时间来源。Label 用于稳定排序与输出。
type Source struct {
	Label string
	At    time.Time
}

// Drift 是单台机器相对参考源的漂移量：本机钟快为正，慢为负。
type Drift struct {
	Machine string
	Offset  time.Duration
}

// Pair 是最终写入日志的时间戳，保留来源标签以判断期望顺序。
type Pair struct {
	Label   string
	At      time.Time
	TrueAt  time.Time // 真实发生时刻，仅用于核对偏差，不落日志
	Seq     int       // 场景内的写入序号，跨机场景下与真实发生顺序一致
	Machine string
}

// Clock 把一台机器的真实时刻换算成它写日志时使用的墙钟读数。
type Clock struct {
	machine string
	offset  time.Duration
}

// Machine 返回机器名。
func (c Clock) Machine() string { return c.machine }

// Stamp 把真实时刻投影成本机墙钟。
func (c Clock) Stamp(truth time.Time) time.Time { return truth.Add(c.offset) }

func clockOf(machine string, drifts []Drift) Clock {
	for _, d := range drifts {
		if d.Machine == machine {
			return Clock{machine: machine, offset: d.Offset}
		}
	}
	return Clock{machine: machine}
}

// Misordered 返回相邻落地时间戳出现倒序的次数，以及前一后一两条。
// 这是最保守的口径：只要相邻两条乱序，就说明该日志切片不可按
// 时间戳重排。
func Misordered(ps []Pair) (int, []Pair) {
	var bad []Pair
	for i := 1; i < len(ps); i++ {
		if ps[i].At.Before(ps[i-1].At) {
			bad = append(bad, ps[i-1], ps[i])
		}
	}
	return len(bad) / 2, bad
}

// Inversions 返回严格逆序对总数，用来衡量乱序的严重程度。
func Inversions(ps []Pair) int {
	n := 0
	for i := 0; i < len(ps); i++ {
		for j := i + 1; j < len(ps); j++ {
			if ps[j].At.Before(ps[i].At) {
				n++
			}
		}
	}
	return n
}

// SortedLabels 按时间戳排序，返回标签序列，便于查看实际顺序。
func SortedLabels(ps []Pair) []string {
	cp := append([]Pair(nil), ps...)
	sort.SliceStable(cp, func(i, j int) bool { return cp[i].At.Before(cp[j].At) })
	out := make([]string, len(cp))
	for i, p := range cp {
		out[i] = p.Label
	}
	return out
}

// SortedTrueLabels 按真实发生时刻排序，作为核对观察顺序的基准。
func SortedTrueLabels(ps []Pair) []string {
	cp := append([]Pair(nil), ps...)
	sort.SliceStable(cp, func(i, j int) bool { return cp[i].TrueAt.Before(cp[j].TrueAt) })
	out := make([]string, len(cp))
	for i, p := range cp {
		out[i] = p.Label
	}
	return out
}
