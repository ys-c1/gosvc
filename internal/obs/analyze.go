package obs

import "time"

// BadPair 是排序失效的一处证据：前一条与后一条本应按真实顺序落地，
// 但时间戳反了。这里同时记录两侧的机器、漂移与真实间隔，便于直接
// 从日志条目定位。
type BadPair struct {
	Prev        Pair
	Next        Pair
	PrevDrift   time.Duration
	NextDrift   time.Duration
	TrueGap     time.Duration
	ObservedGap time.Duration
	GapError    float64 // |观测间隔-真实间隔| / |真实间隔|
}

// GroupResult 是一组漂移量的完整比对结果。
type GroupResult struct {
	Name         string
	Drifts       []Drift
	Pairs        []Pair
	Adjacent     int // 相邻错序条数
	AdjTotal     int // 相邻可比较对数
	Inversions   int // 严格逆序对数
	PairTotal    int
	MaxAbsError  time.Duration // 时间戳相对真实时刻的最大误差
	Span         time.Duration // 真实时间跨度
	ErrorShare   float64       // MaxAbsError / Span
	InversionPct float64       // Inversions / PairTotal
	Bad          []BadPair
}

// OffsetOf 返回机器漂移；未列出的机器视为 0。
func OffsetOf(drifts []Drift, machine string) time.Duration {
	for _, d := range drifts {
		if d.Machine == machine {
			return d.Offset
		}
	}
	return 0
}

// Correct 用已知偏移把日志时间戳换回参考时钟。只有拿到可信偏移
// 才能这么做，而可信偏移来自外部时间源——这正是统一时钟源的依赖。
func Correct(ps []Pair, offsets map[string]time.Duration) []Pair {
	out := make([]Pair, len(ps))
	for i, p := range ps {
		out[i] = p
		out[i].At = p.At.Add(-offsets[p.Machine])
	}
	return out
}

// Analyze 对一组日志时间戳做一次错序与偏差比对。
func Analyze(name string, ps []Pair, drifts []Drift) GroupResult {
	res := GroupResult{Name: name, Drifts: drifts, Pairs: ps, PairTotal: len(ps) * (len(ps) - 1) / 2, AdjTotal: len(ps) - 1}
	if len(ps) > 0 {
		res.Span = ps[len(ps)-1].TrueAt.Sub(ps[0].TrueAt)
	}
	res.Adjacent, _ = Misordered(ps)
	res.Inversions = Inversions(ps)
	for i, p := range ps {
		if d := p.At.Sub(p.TrueAt); abs(d) > res.MaxAbsError {
			res.MaxAbsError = abs(d)
		}
		if i == 0 {
			continue
		}
		prev := ps[i-1]
		if p.At.Before(prev.At) {
			trueGap := p.TrueAt.Sub(prev.TrueAt)
			obsGap := p.At.Sub(prev.At)
			res.Bad = append(res.Bad, BadPair{
				Prev: prev, Next: p,
				PrevDrift: OffsetOf(drifts, prev.Machine), NextDrift: OffsetOf(drifts, p.Machine),
				TrueGap: trueGap, ObservedGap: obsGap, GapError: relErr(trueGap, obsGap),
			})
		}
	}
	if res.Span > 0 {
		res.ErrorShare = float64(res.MaxAbsError) / float64(res.Span)
	}
	if res.PairTotal > 0 {
		res.InversionPct = float64(res.Inversions) / float64(res.PairTotal)
	}
	return res
}

func relErr(want, got time.Duration) float64 {
	if want == 0 {
		if got == 0 {
			return 0
		}
		return 1
	}
	d := float64(got - want)
	if d < 0 {
		d = -d
	}
	return d / float64(want)
}

func abs(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
