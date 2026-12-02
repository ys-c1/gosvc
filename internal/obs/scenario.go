package obs

import "time"

// hop 是请求在四台机器上的固定访问顺序。间隔刻意做成 50ms/300ms/
// 40ms/900ms/80ms/120ms，这样 2s 漂移不会打乱全部字段，5min 漂移
// 会打乱全部字段，两种漂移的对照最清楚。
type hop struct {
	field   string
	machine string
	gap     time.Duration
}

var hops = []hop{
	{"gw.recv_at", "gw-1", 0},
	{"gw.forward_at", "gw-1", 50 * time.Millisecond},
	{"app.accept_at", "app-1", 300 * time.Millisecond},
	{"app.start_at", "app-1", 40 * time.Millisecond},
	{"app.end_at", "app-2", 900 * time.Millisecond},
	{"db.begin_at", "db-1", 80 * time.Millisecond},
	{"db.commit_at", "db-1", 120 * time.Millisecond},
	{"gw.respond_at", "gw-1", 60 * time.Millisecond},
}

// sameSource 构造同源场景：所有机器都按同一时钟源校正后写戳，
// 漂移量被抵消，日志顺序与真实发生顺序一致。
func sameSource(t0 time.Time) []Pair {
	ps := make([]Pair, 0, len(hops))
	truth := t0
	for i, h := range hops {
		truth = truth.Add(h.gap)
		ps = append(ps, Pair{Label: h.field, At: truth, TrueAt: truth, Seq: i, Machine: h.machine})
	}
	return ps
}

// drifted 构造不同步场景：每台机器用自己的墙钟写戳。
func drifted(t0 time.Time, drifts []Drift) []Pair {
	ps := make([]Pair, 0, len(hops))
	truth := t0
	for i, h := range hops {
		truth = truth.Add(h.gap)
		ps = append(ps, Pair{Label: h.field, At: clockOf(h.machine, drifts).Stamp(truth), TrueAt: truth, Seq: i, Machine: h.machine})
	}
	return ps
}

// LocalDurations 构造本机耗时场景。真值刻意相同：app-1 处理 640ms，
// app-2 处理 900ms。取墙钟做差时，机器漂移会直接污染本机时长；
// 取单调时钟做差时漂移不进入结果。
func LocalDurations(drifts []Drift) (wall, mono map[string]time.Duration) {
	truth := map[string][2]time.Duration{
		"app-1": {300 * time.Millisecond, 940 * time.Millisecond},
		"app-2": {980 * time.Millisecond, 1880 * time.Millisecond},
	}
	wall = map[string]time.Duration{}
	mono = map[string]time.Duration{}
	for machine, se := range truth {
		c := clockOf(machine, drifts)
		wall[machine] = c.Stamp(base.Add(se[1])).Sub(c.Stamp(base.Add(se[0])))
		mono[machine] = se[1] - se[0]
	}
	return wall, mono
}

var base = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
