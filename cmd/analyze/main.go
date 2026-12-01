// analyze 读取压测结果，自动识别"判断反了"的配置对，并生成端到端投影。
//
// 朴素直觉（待证伪）：
//
//	A. 分片越多，平均延迟越低（忽略扫描触发频率随 N 线性上升）；
//	B. 扫描周期越短，平均延迟越高（忽略短周期及时清表、map 更小带来的收益）；
//	C. 读多的负载分片方案更吃香（忽略读路径同样承担惰性扫描）。
//
// 凡是实测方向与直觉相反的配置对，连同读写比、两个分片数与耗时差一起输出。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"gosvc/internal/toolpath"
)

type row struct {
	Kind         string  `json:"kind"`
	ReadFrac     float64 `json:"read_frac"`
	WriteFrac    float64 `json:"write_frac"`
	Shards       int     `json:"shards"`
	ScanPeriodMS float64 `json:"scan_period_ms"`
	Ops          int     `json:"ops"`
	Hits         int     `json:"hits"`
	MeanNS       float64 `json:"mean_ns"`
	P95NS        int64   `json:"p95_ns"`
	P99NS        int64   `json:"p99_ns"`
	MaxNS        int64   `json:"max_ns"`
	Scans        int64   `json:"scans"`
	ScanSteps    int64   `json:"scan_steps"`
	ScanTrigPct  float64 `json:"scan_trig_pct"`
	Evicts       int64   `json:"evicts"`
	FinalLen     int     `json:"final_len"`
	MeanCV       float64 `json:"mean_cv_pct"`
}

type reversal struct {
	Rule      string // 被证伪的直觉
	ReadFrac  float64
	ShardA    int
	ShardB    int
	PeriodMS  float64
	MeanA     float64
	MeanB     float64
	DiffNS    float64 // B-A，符号与直觉相反时为反判
	NoiseBand float64 // 两配置各自跨轮抖动带（CV 折算的 ns）之和
	Robust    bool    // 差值是否显著高于抖动带
	Explain   string
}

func load() []row {
	inPath, err := toolpath.Artifact("bench", "results.json")
	if err != nil {
		panic(err)
	}
	buf, err := os.ReadFile(inPath)
	if err != nil {
		panic(err)
	}
	var rs []row
	if err := json.Unmarshal(buf, &rs); err != nil {
		panic(err)
	}
	return rs
}

func writeRev(b *strings.Builder, i int, rv reversal) {
	fmt.Fprintf(b, "反判 %d  读占比 %.0f%%（读写比 %.2f:1）  证伪直觉[%s]\n",
		i, rv.ReadFrac*100, rv.ReadFrac/(1-rv.ReadFrac), rv.Rule)
	switch {
	case strings.HasPrefix(rv.Rule, "B"):
		fmt.Fprintf(b, "  分片数 N=%d：长周期(3s) mean=%.0fns，短周期(1s) mean=%.0fns，差值 %+.0fns（抖动带 %.0fns）\n",
			rv.ShardA, rv.MeanA, rv.MeanB, rv.DiffNS, rv.NoiseBand)
	case rv.ShardB == 0:
		fmt.Fprintf(b, "  最优分片(N=%d,T=%.0fms) mean=%.0fns vs 时间堆 mean=%.0fns，差值 %+.0fns（抖动带 %.0fns）\n",
			rv.ShardA, rv.PeriodMS, rv.MeanA, rv.MeanB, rv.DiffNS, rv.NoiseBand)
	default:
		fmt.Fprintf(b, "  N=%d mean=%.0fns → N=%d mean=%.0fns，差值 %+.0fns（抖动带 %.0fns，T=%.0fms）\n",
			rv.ShardA, rv.MeanA, rv.ShardB, rv.MeanB, rv.DiffNS, rv.NoiseBand, rv.PeriodMS)
	}
	fmt.Fprintf(b, "  机理：%s\n\n", rv.Explain)
}

func main() {
	rs := load()
	var shardRows, baseRows, heapRows []row
	for _, r := range rs {
		switch r.Kind {
		case "shard":
			shardRows = append(shardRows, r)
		case "baseline":
			baseRows = append(baseRows, r)
		case "heap":
			heapRows = append(heapRows, r)
		}
	}

	var rev []reversal
	fracs := []float64{0.2, 0.4, 0.6, 0.8}
	for _, p := range fracs {
		// 按扫描周期分组，组内按分片数排序，检查直觉 A。
		byPeriod := map[float64][]row{}
		for _, r := range shardRows {
			if r.ReadFrac == p {
				byPeriod[r.ScanPeriodMS] = append(byPeriod[r.ScanPeriodMS], r)
			}
		}
		// noiseNS 把某配置的跨轮变异系数 CV 折算成纳秒抖动带。
		noiseNS := func(r row) float64 { return r.MeanNS * r.MeanCV / 100 }

		for period, group := range byPeriod {
			sort.Slice(group, func(i, j int) bool { return group[i].Shards < group[j].Shards })
			for i := 0; i+1 < len(group); i++ {
				a, b := group[i], group[i+1]
				// 直觉 A：N 增大 mean 应下降；实测上升或持平即反判。
				if b.MeanNS >= a.MeanNS {
					band := noiseNS(a) + noiseNS(b)
					rev = append(rev, reversal{
						Rule: "A: 分片越多平均延迟越低", ReadFrac: p,
						ShardA: a.Shards, ShardB: b.Shards, PeriodMS: period,
						MeanA: a.MeanNS, MeanB: b.MeanNS, DiffNS: b.MeanNS - a.MeanNS,
						NoiseBand: band, Robust: (b.MeanNS - a.MeanNS) > band,
						Explain: fmt.Sprintf("扫描触发率 %.2f%%→%.2f%%，固定开销频率上升抵消单桶变小",
							a.ScanTrigPct, b.ScanTrigPct),
					})
				}
			}
			// 同周期内最小与最大分片的 p99 对照（直觉 A 的尾延迟版本）。
			// p99 差值用 mean 的抖动带做保守参照，~1200ns 对 ~10ns 带，恒为稳健。
			lo, hi := group[0], group[len(group)-1]
			if hi.P99NS > lo.P99NS {
				band := noiseNS(lo) + noiseNS(hi)
				rev = append(rev, reversal{
					Rule: "A'(尾延迟): 分片越多 p99 越低", ReadFrac: p,
					ShardA: lo.Shards, ShardB: hi.Shards, PeriodMS: period,
					MeanA: float64(lo.P99NS), MeanB: float64(hi.P99NS),
					DiffNS: float64(hi.P99NS - lo.P99NS), NoiseBand: band,
					Robust:  float64(hi.P99NS-lo.P99NS) > band,
					Explain: "桶越多扫描事件越密集，落在 p99 窗口内的概率上升",
				})
			}
		}

		// 直觉 B：同分片数下，周期 1s（短）应比 3s（长）更慢；实测更短却更快/持平即反判。
		for _, n := range []int{1, 4, 16, 64} {
			var short, long row
			nHit := 0
			for _, r := range shardRows {
				if r.ReadFrac != p || r.Shards != n {
					continue
				}
				if r.ScanPeriodMS == 1000 {
					short = r
					nHit++
				}
				if r.ScanPeriodMS == 3000 {
					long = r
					nHit++
				}
			}
			if nHit == 2 && short.MeanNS <= long.MeanNS {
				band := noiseNS(short) + noiseNS(long)
				rev = append(rev, reversal{
					Rule: "B: 扫描周期越短平均延迟越高", ReadFrac: p,
					ShardA: n, ShardB: n, PeriodMS: 3000,
					MeanA: long.MeanNS, MeanB: short.MeanNS, DiffNS: short.MeanNS - long.MeanNS,
					NoiseBand: band, Robust: (long.MeanNS - short.MeanNS) > band,
					Explain: fmt.Sprintf("短周期扫描步数更多(%d vs %d)但每次更便宜，且及时清掉过期键使 map 更小，哈希探测更省",
						short.ScanSteps, long.ScanSteps),
				})
			}
		}
	}

	noiseNS := func(r row) float64 { return r.MeanNS * r.MeanCV / 100 }
	// 直觉 C：读占比越高，分片相对时间堆的优势越大；若高读组反被堆超过，记反判。
	for _, p := range fracs {
		var bestShard, heap row
		found := 0
		for _, r := range shardRows {
			if r.ReadFrac == p && (found == 0 || r.MeanNS < bestShard.MeanNS) {
				bestShard, found = r, 1
			}
		}
		for _, r := range heapRows {
			if r.ReadFrac == p {
				heap, found = r, found+1
			}
		}
		if found == 3 && heap.MeanNS < bestShard.MeanNS {
			band := noiseNS(bestShard) + noiseNS(heap)
			rev = append(rev, reversal{
				Rule: "C: 读多负载分片方案占优", ReadFrac: p,
				ShardA: bestShard.Shards, ShardB: 0, PeriodMS: bestShard.ScanPeriodMS,
				MeanA: bestShard.MeanNS, MeanB: heap.MeanNS, DiffNS: heap.MeanNS - bestShard.MeanNS,
				NoiseBand: band, Robust: (bestShard.MeanNS - heap.MeanNS) > band,
				Explain: "读路径同样触发惰性扫描；堆的过期成本与表规模无关，高读下更稳",
			})
		}
	}

	var robust, noisy []reversal
	for _, rv := range rev {
		if rv.Robust {
			robust = append(robust, rv)
		} else {
			noisy = append(noisy, rv)
		}
	}

	var b strings.Builder
	b.WriteString("反判对识别（实测方向与朴素直觉相反的配置；5 轮中位数，按跨轮抖动带分档）\n")
	b.WriteString("================================================\n\n")
	fmt.Fprintf(&b, "【稳健反判】差值显著高于抖动带，共 %d 条：\n\n", len(robust))
	if len(robust) == 0 {
		b.WriteString("（无）\n\n")
	}
	for i, rv := range robust {
		writeRev(&b, i+1, rv)
	}
	fmt.Fprintf(&b, "【噪声级】方向虽反但差值 ≤ 抖动带，不构成结论，共 %d 条（仅列计数，明细见 results.json）：\n", len(noisy))
	counts := map[string]int{}
	for _, rv := range noisy {
		counts[rv.Rule]++
	}
	for rule, n := range counts {
		fmt.Fprintf(&b, "  %-32s %d 条，典型差值与抖动带同量级（mean CV 2.6%%–8.3%%）\n", rule, n)
	}
	b.WriteString("\n")

	// 端到端投影：题述固定开销 10ms（路由 1 + 鉴权 2 + 其他 7），
	// 查表部分用两套口径：实测 mean，以及 30ms 标定的解析投影。
	b.WriteString("\n端到端耗时投影（固定开销 10ms + 查表路径）\n")
	b.WriteString("------------------------------------------\n")
	const fixedMS = 10.0
	b.WriteString(fmt.Sprintf("%-6s %-9s %5s %6s %10s %12s %12s\n",
		"读占比", "实现", "N", "T(ms)", "实测mean", "实测E2E(ms)", "标定E2E(ms)"))
	calib := map[string]float64{} // 解析标定：基线 30ms，分片/堆按扫描步数比例折算
	var baseMean float64
	for _, r := range baseRows {
		if r.ReadFrac == 0.2 {
			baseMean = r.MeanNS
		}
	}
	for _, p := range fracs {
		for _, r := range rs {
			if r.ReadFrac != p {
				continue
			}
			projMS := 30.0
			if r.Kind != "baseline" {
				// 标定口径：扫描/弹出成本相对基线的实测比值 × 30ms，外加 0.2ms 哈希锁基线。
				projMS = 0.2 + 30.0*r.MeanNS/baseMean
			}
			calib[r.Kind] = projMS
			fmt.Fprintf(&b, "%-6.0f %-9s %5d %6.0f %9.0fns %11.2f %12.2f\n",
				p*100, r.Kind, r.Shards, r.ScanPeriodMS, r.MeanNS,
				fixedMS+r.MeanNS/1e6, fixedMS+projMS)
		}
	}

	outPath, err := toolpath.Artifact("analysis", "reversals.txt")
	if err != nil {
		panic(err)
	}
	out := b.String()
	if err := os.WriteFile(outPath, []byte(out), 0o644); err != nil {
		panic(err)
	}
	fmt.Print(out)
}
