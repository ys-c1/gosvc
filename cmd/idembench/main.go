// idembench 是幂等表三套实现的确定性压测驱动。
//
// 用虚拟时钟而不是 wall clock：每完成一次操作把时钟拨快固定步长，
// 因此 TTL、扫描周期、过期事件在不同实现之间完全可复现；
// 测到的纳秒数是真实 CPU 执行成本（哈希、加锁、遍历、堆调整），
// 与 sleep / 调度抖动无关。
//
// 输出：
//   - artifacts/bench/results.json  全量结构化结果
//   - artifacts/bench/summary.txt   人读对照表
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"time"

	"gosvc/internal/idem"
	"gosvc/internal/model"
	"gosvc/internal/toolpath"
)

// benchStore 是压测需要的行为面（三套实现都满足）。
type benchStore interface {
	Do(key string, fn func() *model.Resp) (*model.Resp, bool)
	Put(key string, resp *model.Resp)
	Len() int
}

const (
	keyN   = 10000          // 键数（题设：一万）
	opN    = 100000         // 每组操作数
	reps   = 5              // 每个配置独立重复轮数，跨轮取中位数压制调度抖动
	stepNS = int64(200_000) // 每次操作推进的虚拟时间：200µs → 全程 20s，
	// 跨过 2 个 TTL(10s)、20 个短扫描周期(1s)，惰性扫描与过期必然发生。
	ttl       = 10 * time.Second
	scanShort = 1 * time.Second
	scanLong  = 3 * time.Second
)

var readFracs = []float64{0.2, 0.4, 0.6, 0.8}
var shardNs = []int{1, 4, 16, 64}

// result 是一组配置的压测结果。
type result struct {
	Kind         string  `json:"kind"`       // baseline | shard | heap
	ReadFrac     float64 `json:"read_frac"`  // 读请求占比 p
	WriteFrac    float64 `json:"write_frac"` // 1-p
	Shards       int     `json:"shards"`     // 分片数（基线/堆为 0）
	ScanPeriodMS float64 `json:"scan_period_ms"`
	Ops          int     `json:"ops"`
	Hits         int     `json:"hits"`
	Reads        int     `json:"reads"`
	Writes       int     `json:"writes"`
	MeanNS       float64 `json:"mean_ns"`
	P50NS        int64   `json:"p50_ns"`
	P95NS        int64   `json:"p95_ns"`
	P99NS        int64   `json:"p99_ns"`
	MaxNS        int64   `json:"max_ns"`
	Scans        int64   `json:"scans"`
	ScanSteps    int64   `json:"scan_steps"`
	ScanTrigPct  float64 `json:"scan_trig_pct"` // 触发扫描的操作占比
	Evicts       int64   `json:"evicts"`
	FinalLen     int     `json:"final_len"`
	MeanCV       float64 `json:"mean_cv_pct"` // 跨轮 mean 的变异系数：判定信号是否高于抖动
}

func pct(sorted []int64, q float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * q)
	return sorted[idx]
}

// run 驱动一组配置。rng 由调用方播种，保证不同实现拿到同一操作序列。
func run(name string, readFrac float64, s benchStore, clk *idem.Clock, rng *rand.Rand, extra func(r *result)) result {
	// 预填：键年龄均匀分布在 [0, ttl)，模拟稳态下的一万键。
	base := clk.NowNS()
	for i := 0; i < keyN; i++ {
		age := rng.Int63n(int64(ttl))
		clk.Set(base - age)
		s.Put(fmt.Sprintf("k%05d", i), &model.Resp{Code: 200, Body: []byte("paid")})
	}
	clk.Set(base)

	fn := func() *model.Resp { return &model.Resp{Code: 200, Body: []byte("ok")} }
	samples := make([]int64, opN)
	hits, reads, writes := 0, 0, 0

	for i := 0; i < opN; i++ {
		key := fmt.Sprintf("k%05d", rng.Intn(keyN))
		isRead := rng.Float64() < readFrac
		start := clk.NowNS()
		t0 := nanotime()
		if isRead {
			reads++
			if _, hit := s.Do(key, fn); hit {
				hits++
			}
		} else {
			writes++
			s.Do(key, fn) // 未命中即覆盖写；命中则复用，与线上写路径一致
		}
		samples[i] = nanotime() - t0
		clk.Set(start + stepNS)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })

	var sum int64
	for _, v := range samples {
		sum += v
	}
	r := result{
		Kind:      name,
		ReadFrac:  readFrac,
		WriteFrac: 1 - readFrac,
		Ops:       opN,
		Hits:      hits,
		Reads:     reads,
		Writes:    writes,
		MeanNS:    float64(sum) / float64(len(samples)),
		P50NS:     pct(samples, 0.50),
		P95NS:     pct(samples, 0.95),
		P99NS:     pct(samples, 0.99),
		MaxNS:     samples[len(samples)-1],
		FinalLen:  s.Len(),
	}
	if extra != nil {
		extra(&r)
	}
	r.ScanTrigPct = float64(r.Scans) / float64(opN) * 100
	return r
}

// storeFactory 每轮构造一个干净的存储实例（同一虚拟时钟起点）。
type storeFactory func(clk *idem.Clock) benchStore

// runMedian 对同一配置跑 reps 个独立轮（每轮独立 RNG 与干净存储），
// 跨轮对 mean/p99 等取中位数，并计算 mean 的变异系数 CV 用于区分信号与抖动。
func runMedian(name string, readFrac float64, mk storeFactory, extra func(store benchStore, r *result)) result {
	rounds := make([]result, reps)
	for k := 0; k < reps; k++ {
		clk := idem.NewVirtualClock(1_000_000_000)
		rng := rand.New(rand.NewSource(20261202 + int64(readFrac*100) + int64(k)*7919))
		st := mk(clk)
		rounds[k] = run(name, readFrac, st, clk, rng, func(r *result) {
			if extra != nil {
				extra(st, r)
			}
		})
	}

	med := result{
		Kind: name, ReadFrac: readFrac, WriteFrac: 1 - readFrac,
		Ops: opN, Shards: rounds[0].Shards, ScanPeriodMS: rounds[0].ScanPeriodMS,
	}
	med.MeanNS = medianF(rounds, func(r result) float64 { return r.MeanNS })
	med.P50NS = medianI(rounds, func(r result) int64 { return r.P50NS })
	med.P95NS = medianI(rounds, func(r result) int64 { return r.P95NS })
	med.P99NS = medianI(rounds, func(r result) int64 { return r.P99NS })
	med.MaxNS = medianI(rounds, func(r result) int64 { return r.MaxNS })
	med.Scans = medianI(rounds, func(r result) int64 { return r.Scans })
	med.ScanSteps = medianI(rounds, func(r result) int64 { return r.ScanSteps })
	med.Evicts = medianI(rounds, func(r result) int64 { return r.Evicts })
	med.Hits = int(medianI(rounds, func(r result) int64 { return int64(r.Hits) }))
	med.Reads = rounds[0].Reads
	med.Writes = rounds[0].Writes
	med.FinalLen = int(medianI(rounds, func(r result) int64 { return int64(r.FinalLen) }))
	med.ScanTrigPct = float64(med.Scans) / float64(opN) * 100

	// 变异系数 = 跨轮 mean 的标准差 / 中位数 mean。
	var sq float64
	for _, r := range rounds {
		d := r.MeanNS - med.MeanNS
		sq += d * d
	}
	std := math.Sqrt(sq / float64(reps))
	if med.MeanNS > 0 {
		med.MeanCV = std / med.MeanNS * 100
	}
	return med
}

func medianF(rs []result, f func(result) float64) float64 {
	v := make([]float64, len(rs))
	for i, r := range rs {
		v[i] = f(r)
	}
	sort.Float64s(v)
	return v[len(v)/2]
}

func medianI(rs []result, f func(result) int64) int64 {
	v := make([]int64, len(rs))
	for i, r := range rs {
		v[i] = f(r)
	}
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	return v[len(v)/2]
}

func main() {
	jsonPath, err := toolpath.Artifact("bench", "results.json")
	if err != nil {
		panic(err)
	}
	txtPath, err := toolpath.Artifact("bench", "summary.txt")
	if err != nil {
		panic(err)
	}
	var results []result

	for _, p := range readFracs {
		// 基线：单 map，每次读写全表 gc。
		results = append(results, func() result {
			r := runMedian("baseline", p,
				func(clk *idem.Clock) benchStore { return idem.NewWithClock(ttl, clk) }, nil)
			r.ScanPeriodMS = 0
			return r
		}())

		// 时间堆：无扫描参数。
		results = append(results, func() result {
			r := runMedian("heap", p,
				func(clk *idem.Clock) benchStore { return idem.NewHeapWithClock(ttl, clk) },
				func(st benchStore, x *result) { x.Evicts = st.(*idem.HeapStore).Evicts() })
			r.ScanPeriodMS = 0
			return r
		}())

		// 分片：4 种桶数 × 2 种扫描周期。
		for _, period := range []time.Duration{scanShort, scanLong} {
			period := period
			for _, n := range shardNs {
				n := n
				r := runMedian("shard", p,
					func(clk *idem.Clock) benchStore {
						return idem.NewShardWithClock(ttl, period, n, clk)
					},
					func(st benchStore, x *result) {
						ss := st.(*idem.ShardStore)
						x.Scans = ss.Scans()
						x.ScanSteps = ss.ScanSteps()
						x.Shards = ss.ShardCount()
					})
				r.ScanPeriodMS = float64(period) / float64(time.Millisecond)
				results = append(results, r)
			}
		}
	}

	// JSON 全量结果。
	buf, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile(jsonPath, buf, 0o644); err != nil {
		panic(err)
	}

	// 人读摘要。
	txt := renderText(results)
	if err := os.WriteFile(txtPath, []byte(txt), 0o644); err != nil {
		panic(err)
	}
	fmt.Print(txt)
}

func renderText(rs []result) string {
	s := fmt.Sprintf("幂等表压测：键数=10000，每组 100000 次操作 × %d 轮取中位，虚拟步长 200µs（全程 20s），TTL=10s\n", reps)
	s += "mean/p99 单位纳秒（真实 CPU 成本）；CV=跨轮 mean 变异系数（>差值即噪声级）；steps=累计遍历条目数，trig%=扫描触发占比\n\n"
	curP := -1.0
	for _, r := range rs {
		if r.ReadFrac != curP {
			curP = r.ReadFrac
			s += fmt.Sprintf("==== 读占比 %.0f%% / 写占比 %.0f%% ====\n", r.ReadFrac*100, r.WriteFrac*100)
			s += fmt.Sprintf("%-9s %5s %6s %9s %7s %9s %8s %9s %7s %7s\n",
				"impl", "shard", "T(ms)", "mean", "CV%", "p99", "max", "scans", "steps", "trig%")
		}
		s += fmt.Sprintf("%-9s %5d %6.0f %9.1f %7.1f %9d %8d %9d %7d %6.2f%%\n",
			r.Kind, r.Shards, r.ScanPeriodMS, r.MeanNS, r.MeanCV, r.P99NS, r.MaxNS, r.Scans, r.ScanSteps, r.ScanTrigPct)
	}
	return s
}
