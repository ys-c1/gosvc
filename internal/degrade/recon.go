package degrade

// 本文件做“预测 vs 业务对账”的比对：
//
//   - 业务对账口径 = 实际旧值错误条数。用确定性时钟为每个接口生成变化事件与
//     降级读事件，逐条判定返回的缓存值是否已被覆盖（旧值错误），计数。
//   - 预测口径 = 读数 × 精确旧值概率 1-e^{-λA}（以及题目的一阶式 λA）。
//   - 比对输出：每个接口的年龄 A、所属集合 S_A、实际占比 p̂ 与线性预测的
//     占比偏差 (p̂-λA)/λA；线性式越出 [0,1] 的条目单独标 domain_break。
//
// 对账窗口取一周生产流量并按多种子聚合：慢变化接口（analytics λ=0.0005/min）
// 在十分钟窗口里期望变化数只有 0.005，业务对账会数出 0 条旧值；一周窗口
// 乘 128 个种子后才有足够的变化事件让占比收敛。窗口与种子都是显式参数。

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// Window 是一次对账观测窗口：多久、每个接口每个种子读多少次、多少个种子。
type Window struct {
	Duration time.Duration `json:"duration"`
	Reads    int           `json:"reads_per_interface_per_seed"`
	Seeds    int           `json:"seeds"`
	Seed     int64         `json:"base_seed"`
}

// DefaultWindow 是一周生产流量、每接口每种子 2 万次降级读、128 个种子。
// 总读数 = 2 万 × 128 = 256 万条/接口；变化事件用幂律 λ 采样，种子越多
// 慢变化接口的旧值占比越稳定。
func DefaultWindow() Window {
	return Window{Duration: 7 * 24 * time.Hour, Reads: 20_000, Seeds: 128, Seed: 20261206}
}

// AgeGroup 是一组缓存年龄及其对应的可降级集合与对账结果。
// Totals 统计全部 10 个接口（含负对照）；SetTotals 只统计集合内的接口，
// 后者才是“这套降级配置实际会返回的错误条数”。
type AgeGroup struct {
	Age        time.Duration `json:"age"`
	AgeHuman   string        `json:"age_human"`
	Set        Set           `json:"set"`
	SetSize    int           `json:"set_size"`
	Interfaces []ReconRow    `json:"interfaces"`
	Totals     GroupTotals   `json:"totals"`
	SetTotals  GroupTotals   `json:"set_totals"`
	Violations []Violation   `json:"violations,omitempty"`
}

// ReconRow 是一个接口在一次对账中的结果行。
type ReconRow struct {
	InterfaceID string  `json:"interface_id"`
	InSet       bool    `json:"in_set"`
	Age         string  `json:"age"`
	Traffic     int     `json:"traffic"`
	Changes     int     `json:"changes_observed"`
	PredCount   int     `json:"predicted_errors_exact"`
	LinCount    int     `json:"predicted_errors_linear"`
	ReconCount  int     `json:"recon_errors"` // 业务对账实际计得的旧值条数
	ReconShare  float64 `json:"recon_share"`
	PredShare   float64 `json:"pred_share_exact"`
	LinShare    float64 `json:"pred_share_linear"`
	ShareDev    float64 `json:"share_deviation"`     // (p̂ - λA)/λA
	ExactDev    float64 `json:"exact_deviation"`     // (p̂ - p)/p
	DomainBreak bool    `json:"linear_domain_break"` // λA > 1
	Note        string  `json:"note,omitempty"`
}

// GroupTotals 是一组的汇总。
type GroupTotals struct {
	Interfaces   int     `json:"interfaces"`
	Traffic      int     `json:"traffic"`
	ReconErrors  int     `json:"recon_errors"`
	PredErrors   int     `json:"predicted_errors_exact"`
	LinErrors    int     `json:"predicted_errors_linear"`
	ReconShare   float64 `json:"recon_share"`
	PredShare    float64 `json:"pred_share_exact"`
	LinShare     float64 `json:"pred_share_linear"`
	ShareDev     float64 `json:"share_deviation"`
	GrossDev     float64 `json:"gross_share_deviation"`
	DomainBreaks int     `json:"linear_domain_breaks"`
}

// Recon 是全部四组年龄的对账结果。
type Recon struct {
	Window      Window     `json:"window"`
	Interfaces  []string   `json:"interfaces"`
	Groups      []AgeGroup `json:"groups"`
	GrossDevPct float64    `json:"gross_share_deviation_pct"`
}

// DefaultAges 是题目要求的四组缓存年龄：1m / 10m / 30m / 60m。
func DefaultAges() []time.Duration {
	return []time.Duration{time.Minute, 10 * time.Minute, 30 * time.Minute, 60 * time.Minute}
}

// RunRecon 对四组年龄逐接口做业务对账。
func RunRecon(w Window, ages []time.Duration) Recon {
	if len(ages) == 0 {
		ages = DefaultAges()
	}
	if w.Seeds <= 0 {
		w.Seeds = 1
	}
	ids := make([]string, 0, len(Interfaces))
	for _, i := range Interfaces {
		ids = append(ids, i.ID)
	}
	r := Recon{Window: w, Interfaces: ids}

	for _, age := range ages {
		set := EligibleSet(age)
		g := AgeGroup{Age: age, AgeHuman: AgeLabel(age), Set: set, SetSize: set.Len()}
		g.Violations = Validate(set)
		var sumW float64
		for _, iface := range Interfaces {
			row := reconOne(iface, age, w, set.Contains(iface.ID))
			g.Interfaces = append(g.Interfaces, row)
			g.Totals.Traffic += row.Traffic
			g.Totals.ReconErrors += row.ReconCount
			g.Totals.PredErrors += row.PredCount
			g.Totals.LinErrors += row.LinCount
			if row.DomainBreak {
				g.Totals.DomainBreaks++
			}
			wt := float64(row.Traffic)
			sumW += wt
			g.Totals.ReconShare += row.ReconShare * wt
			g.Totals.PredShare += row.PredShare * wt
			g.Totals.LinShare += row.LinShare * wt
		}
		g.Totals.Interfaces = len(g.Interfaces)
		if sumW > 0 {
			g.Totals.ReconShare /= sumW
			g.Totals.PredShare /= sumW
			g.Totals.LinShare /= sumW
		}
		if g.Totals.LinShare > 0 {
			g.Totals.ShareDev = (g.Totals.ReconShare - g.Totals.LinShare) / g.Totals.LinShare
		}
		// 组级占比偏差按接口绝对值加权，避免误差正负抵消掩盖越界。
		z := 0.0
		for _, row := range g.Interfaces {
			z += math.Abs(row.ShareDev) * float64(row.Traffic)
		}
		if sumW > 0 {
			g.Totals.GrossDev = z / sumW
		}
		g.SetTotals = sumGroup(g.Interfaces, true)
		r.Groups = append(r.Groups, g)
	}

	// 全体单接口占比偏差的加权绝对值（跨四组），作为“错的有多大”的汇总。
	totalW, totalAbs := 0.0, 0.0
	for _, g := range r.Groups {
		for _, row := range g.Interfaces {
			if row.Traffic <= 0 || row.LinShare <= 0 {
				continue
			}
			totalAbs += math.Abs(row.ShareDev) * float64(row.Traffic)
			totalW += float64(row.Traffic)
		}
	}
	if totalW > 0 {
		r.GrossDevPct = totalAbs / totalW * 100
	}
	return r
}

// sumGroup 汇总一组接口行；onlyInSet=true 时只统计集合内接口。
func sumGroup(rows []ReconRow, onlyInSet bool) GroupTotals {
	var t GroupTotals
	sumW := 0.0
	for _, row := range rows {
		if onlyInSet && !row.InSet {
			continue
		}
		t.Interfaces++
		t.Traffic += row.Traffic
		t.ReconErrors += row.ReconCount
		t.PredErrors += row.PredCount
		t.LinErrors += row.LinCount
		if row.DomainBreak {
			t.DomainBreaks++
		}
		wt := float64(row.Traffic)
		sumW += wt
		t.ReconShare += row.ReconShare * wt
		t.PredShare += row.PredShare * wt
		t.LinShare += row.LinShare * wt
	}
	if sumW > 0 {
		t.ReconShare /= sumW
		t.PredShare /= sumW
		t.LinShare /= sumW
	}
	if t.LinShare > 0 {
		t.ShareDev = (t.ReconShare - t.LinShare) / t.LinShare
	}
	z := 0.0
	for _, row := range rows {
		if onlyInSet && !row.InSet {
			continue
		}
		z += math.Abs(row.ShareDev) * float64(row.Traffic)
	}
	if sumW > 0 {
		t.GrossDev = z / sumW
	}
	return t
}

// DeviationEntry 是一条“对账判为错”的条目：年龄、集合、偏差。
type DeviationEntry struct {
	Age         string  `json:"age"`
	SetID       string  `json:"set_id"`
	SetSize     int     `json:"set_size"`
	Interface   string  `json:"interface"`
	InSet       bool    `json:"in_set"`
	LinShare    float64 `json:"lin_share"`
	ReconShare  float64 `json:"recon_share"`
	ShareDev    float64 `json:"share_deviation"`
	DomainBreak bool    `json:"linear_domain_break"`
}

// Deviations 返回所有 |占比偏差| > limit 的条目，按 |偏差| 降序。
// 这是“错的要写出年龄、集合与占比偏差”的直接数据来源。
//
// 这里只保留集合内接口：负对照接口（价格等）不参与降级，列进来只会让
// “降级配置错了”与“公式越界了”两件事混在一起。集合外接口另有
// Accident 审计单独处理。
func (r Recon) Deviations(limit float64) []DeviationEntry {
	var out []DeviationEntry
	for _, g := range r.Groups {
		for _, row := range g.Interfaces {
			if !row.InSet || row.LinShare <= 0 || math.Abs(row.ShareDev) <= limit {
				continue
			}
			out = append(out, DeviationEntry{
				Age: g.AgeHuman, SetID: g.Set.ID, SetSize: g.SetSize,
				Interface: row.InterfaceID, InSet: true,
				LinShare: row.LinShare, ReconShare: row.ReconShare,
				ShareDev: row.ShareDev, DomainBreak: row.DomainBreak,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return math.Abs(out[i].ShareDev) > math.Abs(out[j].ShareDev)
	})
	return out
}

// OutsideSet 返回集合外却被计入错误对照的接口行（即“本不该被降级”的接口）。
// 事故里价格接口被塞进 30m 集合，正是这一类的来源。
// 这些接口只在该年龄超过其容忍年龄时才出现。
func (r Recon) OutsideSet() []DeviationEntry {
	var out []DeviationEntry
	for _, g := range r.Groups {
		for _, row := range g.Interfaces {
			i, ok := Lookup(row.InterfaceID)
			if !ok {
				continue
			}
			// 只关心“有业务含义的接口被降级”：容忍 0 的权威数据或
			// 容忍年龄小于当前年龄的接口。
			if row.InSet || i.Tolerance >= g.Age || row.LinShare <= 0 {
				continue
			}
			out = append(out, DeviationEntry{
				Age: g.AgeHuman, SetID: g.Set.ID, SetSize: g.SetSize,
				Interface: row.InterfaceID, InSet: false,
				LinShare: row.LinShare, ReconShare: row.ReconShare,
				ShareDev: row.ShareDev, DomainBreak: row.DomainBreak,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return math.Abs(out[i].ShareDev) > math.Abs(out[j].ShareDev)
	})
	return out
}

// reconOne 对一个接口在年龄 age 下做确定性业务对账，跨全部种子聚合。
func reconOne(i Interface, age time.Duration, w Window, inSet bool) ReconRow {
	var (
		errs, changes, reads int
	)
	for s := 0; s < w.Seeds; s++ {
		ws := w
		ws.Seed = w.Seed + int64(s)*0x9E3779B1
		ch := changeTimes(i, ws)
		changes += len(ch)
		errs += countStaleReads(ch, age, ws.Duration, ws.Reads)
		reads += ws.Reads
	}
	row := ReconRow{
		InterfaceID: i.ID,
		InSet:       inSet,
		Age:         AgeLabel(age),
		Traffic:     reads,
		Changes:     changes,
		ReconCount:  errs,
	}
	if reads > 0 {
		row.ReconShare = float64(errs) / float64(reads)
	}

	p := i.ErrorRateExact(age)
	lin := i.ErrorRateLinear(age)
	row.PredShare = p
	row.LinShare = lin
	row.PredCount = int(math.Round(float64(reads) * p))
	row.LinCount = int(math.Round(float64(reads) * lin))
	row.DomainBreak = lin > 1

	if lin > 0 {
		row.ShareDev = (row.ReconShare - lin) / lin
	}
	if p > 0 {
		row.ExactDev = (row.ReconShare - p) / p
	}
	if !inSet {
		row.Note = "不在可降级集合：本次仅做负对照计数，不应被降级返回"
	}
	return row
}

// changeTimes 生成观测窗口（含 A 长度的预热区间）内的变化时刻（确定性、按种子）。
// 强度 λ 次/分钟 → 期望变化数 λ*D；用逆变换采样指数间隔。
//
// 变化从 -MaxAgeMS 开始而不是从 0 开始：这样窗口内的第一条读（t=0）也有
// 完整的 A 长回看区间，满足平稳性前提；否则窗口头部会系统性少计旧值。
func changeTimes(i Interface, w Window) []int64 {
	state := uint64(w.Seed) ^ uint64(len(i.ID))*0x9E3779B97F4A7C15 ^ uint64(i.Path[0])
	next := func() float64 {
		state += 0x9E3779B97F4A7C15
		z := state
		z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
		z = (z ^ (z >> 27)) * 0x94D049BB133111EB
		z ^= z >> 31
		return float64(z>>11)/float64(uint64(1)<<53) + 1.0/float64(uint64(1)<<53)
	}
	ratePerMS := i.ChangePerMin / 60000.0
	durMS := w.Duration.Milliseconds()
	var out []int64
	t := -float64(MaxAgeMS)
	for {
		gap := -math.Log(next()) / ratePerMS
		t += gap
		if t > float64(durMS) {
			break
		}
		out = append(out, int64(t))
		if len(out) > 1<<22 {
			break
		}
	}
	return out
}

// countStaleReads 精确计数。
//
// 第 k 次读的响应时刻 t_k = k·D/(R-1)。该读是旧值 ⇔ 回看区间 (t_k-A, t_k]
// 内存在变化。按“读看见的最后一个变化”分段计数：若 c_j 是 ≤ t_k 的最后一个
// 变化，则 t_k 在 [c_j, c_{j+1}) 内一律看见 c_j；只有 t_k < c_j + A 时才是旧值。
// 因此第 j 条变化贡献的读时刻区间是
//
//	t ∈ [c_j, min(c_{j+1}, c_j+A) )
//
// 每条变化的区间与下一条变化截断，故区间互不相交，不存在重复计数
// （这正是“对每条读做存在性判定”的等价写法，但复杂度从 O(R log C) 降到
// O(C)）。
func countStaleReads(changes []int64, age time.Duration, dur time.Duration, reads int) int {
	if reads <= 0 || len(changes) == 0 || age <= 0 {
		return 0
	}
	durMS := dur.Milliseconds()
	aMS := age.Milliseconds()
	span := int64(reads - 1) // t_k = k*durMS/span

	total := 0
	for j, c := range changes {
		hi := c + aMS - 1 // 读时刻 < c+A（毫秒整数）
		if j+1 < len(changes) && changes[j+1]-1 < hi {
			hi = changes[j+1] - 1 // 下一条变化抢占后的读看见新值
		}
		lo := c
		if lo >= durMS || hi < lo {
			continue
		}
		if hi >= durMS {
			hi = durMS
		}
		// k ∈ [ceil(lo*span/durMS), floor(hi*span/durMS)]，读时刻值 ≤ hi。
		kLo := ceilDiv(lo*span, durMS)
		kHi := floorDiv(hi*span, durMS)
		if kLo < 0 {
			kLo = 0
		}
		if kHi > int64(reads-1) {
			kHi = int64(reads - 1)
		}
		if kHi >= kLo {
			total += int(kHi - kLo + 1)
		}
	}
	return total
}

// MaxAgeMS 是变化过程的预热长度（毫秒）：等于最长缓存年龄，保证窗口内
// 每条读的回看区间都有变化可供判定（平稳性）。
const MaxAgeMS int64 = 60 * 60 * 1000

// FormatRow 把一行对账写成便于阅读的一行文本。
func FormatRow(r ReconRow) string {
	flag := ""
	if r.DomainBreak {
		flag = " [线性式越界]"
	}
	return fmt.Sprintf("%-14s age=%-3s inSet=%-5v reads=%7d errs=%7d share=%7.4f%% lin=%7.4f%% dev=%+8.2f%%%s",
		r.InterfaceID, r.Age, r.InSet, r.Traffic, r.ReconCount, r.ReconShare*100, r.LinShare*100, r.ShareDev*100, flag)
}

func ceilDiv(a, b int64) int64 {
	if b <= 0 {
		return 0
	}
	if a >= 0 {
		return (a + b - 1) / b
	}
	return -((-a) / b)
}

func floorDiv(a, b int64) int64 {
	if b <= 0 {
		return 0
	}
	q := a / b
	if a < 0 && a%b != 0 {
		q--
	}
	return q
}
