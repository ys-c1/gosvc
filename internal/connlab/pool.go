package connlab

import (
	"container/heap"
	"math"
	"math/rand"
	"sort"
	"time"
)

// ProfileSegment 是晚高峰到达率曲线的一段（恒定速率，泊松到达）。
type ProfileSegment struct {
	StartS int     `json:"start_s"`
	EndS   int     `json:"end_s"`
	Rate   float64 `json:"rate_per_s"` // 个请求/秒
}

// EveningProfile 是 30 分钟晚高峰曲线（19:30-20:00 的抽象），
// 六段各 5 分钟：爬坡 -> 双峰平台 30 req/s -> 回落。
// 峰值 λ*=30 req/s 是题目未指定、由本实验显式声明的负载假设；
// 结论对 λ 的敏感性由 Crossover 临界速率表给出。
func EveningProfile() []ProfileSegment {
	return []ProfileSegment{
		{StartS: 0, EndS: 300, Rate: 12},
		{StartS: 300, EndS: 600, Rate: 20},
		{StartS: 600, EndS: 900, Rate: 30},
		{StartS: 900, EndS: 1200, Rate: 30},
		{StartS: 1200, EndS: 1500, Rate: 22},
		{StartS: 1500, EndS: 1800, Rate: 14},
	}
}

// PeakRate 是曲线峰值到达率。
func PeakRate(p []ProfileSegment) float64 {
	m := 0.0
	for _, s := range p {
		if s.Rate > m {
			m = s.Rate
		}
	}
	return m
}

// RateAt 返回 t（虚拟时刻）所在段的到达率；超出窗口返回 0。
func RateAt(p []ProfileSegment, t time.Duration) float64 {
	sec := t.Seconds()
	for _, s := range p {
		if sec >= float64(s.StartS) && sec < float64(s.EndS) {
			return s.Rate
		}
	}
	return 0
}

// SimConfig 是一次池仿真的参数。
type SimConfig struct {
	PoolSize int              // 池大小 P（题目取 20）
	Hold     time.Duration    // 每个请求借到连接后的持有时长（= 该架构的事务持连时间）
	Profile  []ProfileSegment // 到达率曲线
	Window   time.Duration    // 监控窗口长度
	Bucket   time.Duration    // 监控采样桶（曲线粒度）
	Seed     int64            // 随机种子（固定 -> 可复现）
	Arrivals []time.Duration  // 可选：显式到达时刻表（测试用确定性负载）；非空时忽略 Profile/Seed
}

func (c SimConfig) validate() error {
	if c.PoolSize < 1 {
		return errPool("PoolSize 必须 >= 1")
	}
	if c.Hold <= 0 {
		return errPool("Hold 必须 > 0")
	}
	if c.Window <= 0 || c.Bucket <= 0 || c.Bucket > c.Window {
		return errPool("Window/Bucket 配置非法")
	}
	if len(c.Arrivals) == 0 && len(c.Profile) == 0 {
		return errPool("Profile 与 Arrivals 不能同时为空")
	}
	return nil
}

type poolErr string

func (e poolErr) Error() string { return "connlab: " + string(e) }
func errPool(s string) error    { return poolErr(s) }

// Change 是监控电平的一次跳变（busy 或 queue 长度）。
type Change struct {
	At    time.Duration
	Level int
}

// Bucket 是一个监控采样桶的对账数据。
type Bucket struct {
	Index       int     `json:"index"`
	TS          float64 `json:"t_s"`         // 桶末时刻（秒）
	Rate        float64 `json:"rate_per_s"`  // 该桶到达率
	LittleBusy  float64 `json:"little_busy"` // Little 定律预测占用 = λ·Hold
	BusyAvg     float64 `json:"busy_avg"`    // 桶内平均占用连接数（面积积分）
	BusyMax     int     `json:"busy_max"`    // 桶内瞬时峰值占用
	BusyScrape  int     `json:"busy_scrape"` // 桶末抓取值（模拟监控 scrape）
	QueueAvg    float64 `json:"queue_avg"`
	QueueMax    int     `json:"queue_max"`
	QueueScrape int     `json:"queue_scrape"`
}

// Request 是仿真中的一个请求及其生命周期。
type Request struct {
	ID       int
	Arrive   time.Duration
	Acquired time.Duration // 借到连接的时刻（排队后）
	Released time.Duration
	Wait     time.Duration
}

// SimResult 是一次仿真的完整结果。
type SimResult struct {
	Buckets      []Bucket
	BusyChanges  []Change
	QueueChanges []Change
	Requests     []*Request
	PeakBusy     int
	MaxQueue     int
	Served       int
	// 峰值平台段（Rate==PeakRate 的桶）内的统计，供四组对账取数。
	PeakBucketBusyAvg  float64 // 峰值段各桶 busy_avg 的最大值（曲线峰值读数）
	PeakPlateauBusyAvg float64 // 峰值段各桶 busy_avg 的平均值（稳态对账读数）
	PeakPlateauCount   int     // 峰值段桶数
	PeakBucketBusyMax  int     // 峰值段各桶 busy_max 的最大值（瞬时尖峰）
	PeakQueueMax       int
	WaitP50            time.Duration
	WaitP95            time.Duration
	WaitP99            time.Duration
	WaitMax            time.Duration
}

// releaseEvent 是连接归还事件（最小堆按时刻）。
type releaseEvent struct {
	at  time.Duration
	req *Request
}

type releaseHeap []releaseEvent

func (h releaseHeap) Len() int           { return len(h) }
func (h releaseHeap) Less(i, j int) bool { return h[i].at < h[j].at }
func (h releaseHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *releaseHeap) Push(x any)        { *h = append(*h, x.(releaseEvent)) }
func (h *releaseHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

// Simulate 跑离散事件仿真：泊松/确定性到达，P 个连接，FIFO 无限等待队列。
// 连接在请求借到后占用 Hold（排队时间不占连接），归还后立即按 FIFO  promotion。
func Simulate(cfg SimConfig) (*SimResult, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	arrivals := cfg.Arrivals
	if arrivals == nil {
		arrivals = genPoissonArrivals(cfg.Profile, cfg.Seed)
	}

	res := &SimResult{}
	busy := 0
	q := make([]*Request, 0)
	rh := &releaseHeap{}
	heap.Init(rh)

	emitBusy := func(at time.Duration) {
		res.BusyChanges = append(res.BusyChanges, Change{At: at, Level: busy})
		if busy > res.PeakBusy {
			res.PeakBusy = busy
		}
	}
	emitQueue := func(at time.Duration) {
		res.QueueChanges = append(res.QueueChanges, Change{At: at, Level: len(q)})
		if len(q) > res.MaxQueue {
			res.MaxQueue = len(q)
		}
	}

	ai := 0
	reqID := 0
	// 主循环：下一事件时刻 = 下一到达 与 最早归还 的较小者。
	for ai < len(arrivals) || len(*rh) > 0 {
		var t time.Duration
		nextArr := time.Duration(math.MaxInt64)
		if ai < len(arrivals) {
			nextArr = arrivals[ai]
		}
		nextRel := time.Duration(math.MaxInt64)
		if len(*rh) > 0 {
			nextRel = (*rh)[0].at
		}
		if nextArr <= nextRel {
			t = nextArr
		} else {
			t = nextRel
		}

		// 1) 先处理同一时刻的全部归还，释放连接并 promotion 队列。
		for len(*rh) > 0 && (*rh)[0].at == t {
			ev := heap.Pop(rh).(releaseEvent)
			ev.req.Released = t
			busy--
			emitBusy(t)
			res.Served++
			for busy < cfg.PoolSize && len(q) > 0 {
				rq := q[0]
				q = q[1:]
				rq.Acquired = t
				rq.Wait = t - rq.Arrive
				busy++
				emitBusy(t)
				emitQueue(t)
				heap.Push(rh, releaseEvent{at: t + cfg.Hold, req: rq})
			}
			emitQueue(t)
		}

		// 2) 处理同一时刻的全部到达。
		for ai < len(arrivals) && arrivals[ai] == t {
			r := &Request{ID: reqID, Arrive: t}
			reqID++
			res.Requests = append(res.Requests, r)
			if busy < cfg.PoolSize {
				r.Acquired = t
				busy++
				emitBusy(t)
				heap.Push(rh, releaseEvent{at: t + cfg.Hold, req: r})
			} else {
				q = append(q, r)
				emitQueue(t)
			}
			ai++
		}
	}

	// 汇总等待分布（Request 全程以指针传递，生命周期字段已回填）。
	waits := make([]time.Duration, 0, len(res.Requests))
	for _, r := range res.Requests {
		waits = append(waits, r.Wait)
	}
	sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
	if len(waits) > 0 {
		res.WaitP50 = percentile(waits, 0.50)
		res.WaitP95 = percentile(waits, 0.95)
		res.WaitP99 = percentile(waits, 0.99)
		res.WaitMax = waits[len(waits)-1]
	}

	res.Buckets = bucketize(res.BusyChanges, res.QueueChanges, cfg)
	// 峰值平台段统计。
	peakRate := PeakRate(cfg.Profile)
	plateauSum := 0.0
	for _, b := range res.Buckets {
		if math.Abs(b.Rate-peakRate) < 1e-9 {
			res.PeakPlateauCount++
			plateauSum += b.BusyAvg
			if b.BusyAvg > res.PeakBucketBusyAvg {
				res.PeakBucketBusyAvg = b.BusyAvg
			}
			if b.BusyMax > res.PeakBucketBusyMax {
				res.PeakBucketBusyMax = b.BusyMax
			}
			if b.QueueMax > res.PeakQueueMax {
				res.PeakQueueMax = b.QueueMax
			}
		}
	}
	if res.PeakPlateauCount > 0 {
		res.PeakPlateauBusyAvg = plateauSum / float64(res.PeakPlateauCount)
	}
	return res, nil
}

// genPoissonArrivals 按分段速率生成泊松到达时刻（秒精度转纳秒），
// 每段内用指数间隔，种子固定。
func genPoissonArrivals(profile []ProfileSegment, seed int64) []time.Duration {
	rng := rand.New(rand.NewSource(seed))
	var out []time.Duration
	for _, seg := range profile {
		if seg.Rate <= 0 {
			continue
		}
		rate := seg.Rate
		cur := float64(seg.StartS)
		end := float64(seg.EndS)
		for cur < end {
			// 指数间隔均值 1/rate；Knuth 逆变换。
			u := rng.Float64()
			if u == 0 {
				u = 1e-12
			}
			gap := -math.Log(1-u) / rate
			cur += gap
			if cur >= end {
				break
			}
			out = append(out, time.Duration(cur*float64(time.Second)))
		}
	}
	return out
}

func percentile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(q*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// bucketize 把跳变事件积分成桶序列。
func bucketize(busyCh, queueCh []Change, cfg SimConfig) []Bucket {
	n := int(cfg.Window / cfg.Bucket)
	busyArea := make([]float64, n) // 单位：level * 纳秒
	busyMax := make([]int, n)
	qArea := make([]float64, n)
	qMax := make([]int, n)

	integrate := func(changes []Change, area []float64, mx []int) {
		ci := 0
		level := 0
		cur := time.Duration(0)
		applyInterval := func(t0, t1 time.Duration, lvl int) {
			if t1 <= t0 {
				return
			}
			a, b := t0, t1
			for a < b {
				k := int(a / cfg.Bucket)
				if k >= n {
					return
				}
				boundary := time.Duration(k+1) * cfg.Bucket
				segEnd := b
				if boundary < segEnd {
					segEnd = boundary
				}
				area[k] += float64(lvl) * float64(segEnd-a)
				if lvl > mx[k] {
					mx[k] = lvl
				}
				a = segEnd
			}
		}
		for ci < len(changes) {
			at := changes[ci].At
			if at > cfg.Window {
				break
			}
			applyInterval(cur, at, level)
			cur = at
			for ci < len(changes) && changes[ci].At == at {
				level = changes[ci].Level
				ci++
			}
			k := int(at / cfg.Bucket)
			if k < n && level > mx[k] {
				mx[k] = level
			}
		}
		applyInterval(cur, cfg.Window, level)
	}
	integrate(busyCh, busyArea, busyMax)
	integrate(queueCh, qArea, qMax)

	// 桶末抓取值：把变化扫到每个边界。
	busyScrape := scrapeAt(busyCh, cfg.Window, cfg.Bucket, n)
	qScrape := scrapeAt(queueCh, cfg.Window, cfg.Bucket, n)

	buckets := make([]Bucket, n)
	for k := 0; k < n; k++ {
		bEnd := time.Duration(k+1) * cfg.Bucket
		rate := RateAt(cfg.Profile, bEnd-time.Nanosecond)
		buckets[k] = Bucket{
			Index:       k,
			TS:          bEnd.Seconds(),
			Rate:        rate,
			LittleBusy:  rate * cfg.Hold.Seconds(),
			BusyAvg:     busyArea[k] / float64(cfg.Bucket),
			BusyMax:     busyMax[k],
			BusyScrape:  busyScrape[k],
			QueueAvg:    qArea[k] / float64(cfg.Bucket),
			QueueMax:    qMax[k],
			QueueScrape: qScrape[k],
		}
	}
	return buckets
}

func scrapeAt(changes []Change, window, bd time.Duration, n int) []int {
	out := make([]int, n)
	ci := 0
	level := 0
	for k := 0; k < n; k++ {
		b1 := time.Duration(k+1) * bd
		for ci < len(changes) && changes[ci].At <= b1 {
			level = changes[ci].Level
			ci++
		}
		out[k] = level
	}
	return out
}

// LittleBusy 用 Little 定律计算峰值速率下的平均占用连接数 N = λ·T。
func LittleBusy(ratePerS float64, hold time.Duration) float64 {
	return ratePerS * hold.Seconds()
}

// CriticalRate 是某持连时长下把池打满的临界到达率 λ_crit = P / T（req/s）。
// λ > λ_crit 时稳态需求超过池容，必然排队。
func CriticalRate(poolSize int, hold time.Duration) float64 {
	return float64(poolSize) / hold.Seconds()
}
