package bench

import (
	"fmt"
	"math"
	"sort"
	"time"

	"gosvc/internal/mw"
)

// Tier 是白名单里的一档：速率决定每秒许可，容量决定瞬时突发。
// 示例配置统一取 Capacity = 5 × Rate，即空桶回满时间 C/r = 5s。
type Tier struct {
	Name     string
	Rate     float64
	Capacity float64
}

// ExampleTiers 是题设三档：每秒 5 / 20 / 100，容量取速率的五倍。
func ExampleTiers() []Tier {
	return []Tier{
		{Name: "basic", Rate: 5, Capacity: 25},
		{Name: "standard", Rate: 20, Capacity: 100},
		{Name: "premium", Rate: 100, Capacity: 500},
	}
}

// Group 是被压测的一组租户：Declared 是白名单声明的档位，
// Rate/Capacity 是限流器里实际生效的桶参数（配置漂移时两者会不一致）。
type Group struct {
	Name     string
	Declared string
	Rate     float64
	Capacity float64
	Note     string
}

// ExampleGroups 是四组对照：三个正常档位，外加一组“白名单声明 basic、
// 实际却按 premium 的桶运行”的漂移租户，用于暴露档位误判。
func ExampleGroups() []Group {
	return []Group{
		{Name: "g-basic", Declared: "basic", Rate: 5, Capacity: 25},
		{Name: "g-standard", Declared: "standard", Rate: 20, Capacity: 100},
		{Name: "g-premium", Declared: "premium", Rate: 100, Capacity: 500},
		{Name: "g-drift", Declared: "basic", Rate: 100, Capacity: 500,
			Note: "白名单声明 basic，实际按 premium 桶运行"},
	}
}

// mwLimit 把一组租户的实际桶参数转成限流中间件参数。
func mwLimit(g Group) mw.Limit { return mw.Limit{Rate: g.Rate, Burst: g.Capacity} }

// nearestTier 按对数距离归入最近的档位：档位速率近似等比，用比例而非差值衡量更稳。
func nearestTier(rate float64, tiers []Tier) (Tier, int) {
	best := tiers[0]
	bestDist := math.Inf(1)
	bestIdx := 0
	for i, t := range tiers {
		d := math.Abs(math.Log(rate / t.Rate))
		if d < bestDist {
			best, bestDist, bestIdx = t, d, i
		}
	}
	return best, bestIdx
}

func tierIndex(name string, tiers []Tier) int {
	for i, t := range tiers {
		if t.Name == name {
			return i
		}
	}
	return -1
}

// Row 是一组租户在某个压测时长下的对照结果。
type Row struct {
	Group        string
	Declared     string
	Rate         float64
	Capacity     float64
	Duration     time.Duration
	Load         float64
	Sent         int
	Rejected     int
	Predicted    int
	Saturated    bool // 是否有拒绝，只有压满时拒绝数才携带 (r,C) 信息
	Inferred     float64
	InferredTier string
	TierDist     int
	Deviation    float64 // 实测反解速率 − 真实速率
}

// Compare 对四组租户在各时长下压测，并按声明的档位反解、对照。
func Compare(groups []Group, tiers []Tier, load float64, durations []time.Duration) []Row {
	var rows []Row
	for _, g := range groups {
		declIdx := tierIndex(g.Declared, tiers)
		for _, d := range durations {
			r := Run(g.Name, mwLimit(g), load, d)
			row := Row{
				Group: g.Name, Declared: g.Declared, Rate: g.Rate, Capacity: g.Capacity,
				Duration: d, Load: load, Sent: r.Sent, Rejected: r.Rejected,
				Predicted: r.PredictedRejected(), Saturated: r.Rejected > 0,
			}
			if row.Saturated {
				row.Inferred = r.InferredRate()
				t, idx := nearestTier(row.Inferred, tiers)
				row.InferredTier = t.Name
				row.TierDist = idx - declIdx
				if row.TierDist < 0 {
					row.TierDist = -row.TierDist
				}
				row.Deviation = row.Inferred - g.Rate
			}
			rows = append(rows, row)
		}
	}
	return rows
}

// OverOneTierMisjudged 返回档位误判超过一档的行。
func OverOneTierMisjudged(rows []Row) []Row {
	var out []Row
	for _, r := range rows {
		if r.Saturated && r.TierDist > 1 {
			out = append(out, r)
		}
	}
	return out
}

// Print 输出主对照表与超一档误判清单。
func Print(rows []Row) {
	fmt.Printf("%-10s %-9s %5s %5s %8s %7s %7s %10s %10s %8s\n",
		"group", "declared", "rate", "cap", "duration", "rej", "pred", "inferred", "inferredTier", "Δtier")
	for _, r := range rows {
		inferred := "-"
		tier := "-"
		dist := "-"
		if r.Saturated {
			inferred = fmt.Sprintf("%.2f", r.Inferred)
			tier = r.InferredTier
			dist = fmt.Sprintf("%d", r.TierDist)
		}
		fmt.Printf("%-10s %-9s %5.0f %5.0f %7.1fs %7d %7d %10s %10s %8s\n",
			r.Group, r.Declared, r.Rate, r.Capacity, r.Duration.Seconds(),
			r.Rejected, r.Predicted, inferred, tier, dist)
	}

	bad := OverOneTierMisjudged(rows)
	if len(bad) == 0 {
		fmt.Println("\n无超过一档的误判。")
		return
	}
	fmt.Printf("\n误判超一档 %d 行（档位 / 实测速率 / 偏差）：\n", len(bad))
	for _, r := range bad {
		fmt.Printf("  %-10s declared=%-9s duration=%6.1fs inferredRate=%8.2f/s deviation=%+8.2f/s (%.0f%%)\n",
			r.Group, r.Declared, r.Duration.Seconds(), r.Inferred, r.Deviation, 100*r.Deviation/r.Rate)
	}
}

// RatioTable 打印每档的容量/速率比与“空桶回满时间”。
func RatioTable(tiers []Tier) {
	fmt.Println("tier      rate/s  capacity  C/r (burst seconds)  instant burst")
	for _, t := range tiers {
		fmt.Printf("%-9s %6.0f %9.0f %16.1fs %15.0f\n", t.Name, t.Rate, t.Capacity, t.Capacity/t.Rate, t.Capacity)
	}
}

// SortedDur 便于多组结果稳定排序展示。
func SortedDur(rows []Row) {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Duration < rows[j].Duration })
}

// Grid 由速率集合与容量集合做笛卡尔积，去重后作为候选搭配。
func Grid(rates, capacities []float64) []Pair {
	seen := map[Pair]bool{}
	var out []Pair
	for _, r := range rates {
		for _, c := range capacities {
			p := Pair{Rate: r, Capacity: c}
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rate != out[j].Rate {
			return out[i].Rate < out[j].Rate
		}
		return out[i].Capacity < out[j].Capacity
	})
	return out
}

// CountDistinguishable 返回候选两两之间在该时长下可区分的对数，以及总对数。
func CountDistinguishable(cands []Pair, load float64, d time.Duration) (int, int) {
	dist, total := 0, 0
	for i := 0; i < len(cands); i++ {
		for j := i + 1; j < len(cands); j++ {
			total++
			if Distinguishable(cands[i], cands[j], load, d) {
				dist++
			}
		}
	}
	return dist, total
}

// PrintDisambiguation 打印各时长下“能被唯一反解”的搭配集合：
// 一组搭配唯一可反解，当且仅当它与候选中其余每一组都能区分。
// 另给出两两可区分对数，用来看清集合扩大的过程。
func PrintDisambiguation(cands []Pair, load float64, durations []time.Duration) {
	fmt.Printf("候选 %d 组搭配，到达强度 %.0f/s\n", len(cands), load)
	fmt.Println("duration   unique/candidates   distinguishable pairs")
	prev := -1
	for _, d := range durations {
		dist, total := CountDistinguishable(cands, load, d)
		uniq := 0
		for i := range cands {
			ok := true
			for j := range cands {
				if i != j && !Distinguishable(cands[i], cands[j], load, d) {
					ok = false
					break
				}
			}
			if ok {
				uniq++
			}
		}
		fmt.Printf("%7.1fs %10d/%-10d %8d/%d\n", d.Seconds(), uniq, len(cands), dist, total)
		if prev >= 0 && dist < prev {
			fmt.Printf("  ! 不单调：上一档 %d 对，本档 %d 对\n", prev, dist)
		}
		prev = dist
	}
}

// PrintTiers 打印档位参数与容量/速率比。
func PrintTiers(tiers []Tier) {
	fmt.Println("tier      rate/s  capacity  C/r(s)  instant burst")
	for _, t := range tiers {
		fmt.Printf("%-9s %6.0f %9.0f %7.1f %14.0f\n", t.Name, t.Rate, t.Capacity, t.Capacity/t.Rate, t.Capacity)
	}
}
