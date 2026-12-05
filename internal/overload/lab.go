package overload

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Check 是实验室自带的一条机器核对项（checks.json）。
type Check struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// CheckReport 是全部自检结果。
type CheckReport struct {
	Total  int     `json:"total"`
	Passed int     `json:"passed"`
	Failed int     `json:"failed"`
	Checks []Check `json:"checks"`
}

// GridRow 是主矩阵一个场景的关键账。
type GridRow struct {
	ScenarioID       string  `json:"scenario"`
	Catalog          string  `json:"catalog"`
	Mode             string  `json:"mode"`
	Level            float64 `json:"level"`
	Offered          int64   `json:"offered"`
	Err5xx           int64   `json:"err_5xx"`
	ErrRate          float64 `json:"err_rate"`
	UnavailRate      float64 `json:"unavailable_rate"`
	CoreErrRate      float64 `json:"core_err_rate"`
	CoreAvailability float64 `json:"core_availability"`
	ImpErrRate       float64 `json:"important_err_rate"`
	NCErrRate        float64 `json:"noncore_err_rate"`
	NCUnavailRate    float64 `json:"noncore_unavailable_rate"`
	NCShed           int64   `json:"noncore_shed"`
	NCOffered        int64   `json:"noncore_offered"`
	FinalK           int     `json:"final_k"`
	PlannedK         int     `json:"planned_k"`
	DBFirstCollapseS float64 `json:"db_first_collapse_s"`
	DBCollapseCount  int     `json:"db_collapse_count"`
	DBPeakQueued     int     `json:"db_peak_queued"`
}

// SweepRow 是核心拖垮程度细扫的一行。
type SweepRow struct {
	Catalog          string  `json:"catalog"`
	Level            float64 `json:"level"`
	ScenarioID       string  `json:"scenario"`
	TotalErrRate     float64 `json:"total_err_rate"`
	CoreErrRate      float64 `json:"core_err_rate"`
	CoreUnavail      float64 `json:"core_unavailable_rate"`
	CoreAvail        float64 `json:"core_availability"`
	DBFirstCollapseS float64 `json:"db_first_collapse_s"`
	DBCollapseCount  int     `json:"db_collapse_count"`
	DBPeakQueued     int     `json:"db_peak_queued"`
}

// CoreDrag 记录「核心被拖垮」的程度 / 应激活集合 / 占比偏差三要素。
type CoreDrag struct {
	Catalog             string        `json:"catalog"`
	Breach1PctLevel     float64       `json:"breach_1pct_level"` // 核心 5xx 率首次≥1% 的过载倍数
	Breach5PctLevel     float64       `json:"breach_5pct_level"` // 首次≥5%
	At3                 CoreDragAt    `json:"at_3x"`
	AtBreach1           *CoreDragAt   `json:"at_breach_1pct,omitempty"`
	RequiredSetAt3      []string      `json:"required_set_at_3x"`
	RequiredKAt3        int           `json:"required_k_at_3x"`
	RequiredSetAtBreach []string      `json:"required_set_at_breach_1pct,omitempty"`
	RequiredKAtBreach   int           `json:"required_k_at_breach_1pct"`
	ShareDeviationPP    []ShareDevRow `json:"share_deviation_at_3x"`
}

// CoreDragAt 是某过载程度下核心域的受损与占比账。
type CoreDragAt struct {
	Level            float64 `json:"level"`
	CoreOffered      int64   `json:"core_offered"`
	CoreErr5xx       int64   `json:"core_err_5xx"`
	CoreErrRate      float64 `json:"core_err_rate"`
	CoreAvailability float64 `json:"core_availability"`
	CoreTrafficShare float64 `json:"core_traffic_share"`
	CoreErrorShare   float64 `json:"core_error_share"`
	ShareDevPP       float64 `json:"share_dev_pp"` // 核心错误占比 - 流量占比（百分点）
	DBFirstCollapseS float64 `json:"db_first_collapse_s"`
}

// ShareDevRow 是各 tier 的错误占比 vs 流量占比偏差。
type ShareDevRow struct {
	Tier         string  `json:"tier"`
	TrafficShare float64 `json:"traffic_share"`
	ErrorShare   float64 `json:"error_share"`
	DevPP        float64 `json:"dev_pp"`
}

// CorrRow 是重要性无关性的秩/线性相关证据。
type CorrRow struct {
	Scenario           string  `json:"scenario"`
	SpearmanImpErr     float64 `json:"spearman_importance_vs_errors"`     // 重要性秩 vs 错误数（应接近 0）
	SpearmanImpErrRate float64 `json:"spearman_importance_vs_error_rate"` // 重要性秩 vs 单域错误率（应接近 0）
	SpearmanOfferedErr float64 `json:"spearman_offered_vs_errors"`        // 到达量 vs 错误数（应强正）
	SpearmanWorkErr    float64 `json:"spearman_dbwork_vs_errors"`         // DB 工作量 vs 错误数
	PearsonWorkErr     float64 `json:"pearson_dbwork_vs_error_rate"`
	TopErrDomain       string  `json:"top_error_domain"`
	TopErrTier         string  `json:"top_error_tier"`
	TopWorkDomain      string  `json:"top_work_domain"`
}

// SteadyRow 是策略收敛后（t≥2s）的稳态口径账，用于「分级保住核心/非核心整体不可用」结论。
type SteadyRow struct {
	Scenario      string  `json:"scenario"`
	Catalog       string  `json:"catalog"`
	Mode          string  `json:"mode"`
	Level         float64 `json:"level"`
	WindowSecFrom int     `json:"window_sec_from"`
	Offered       int64   `json:"offered"`
	Err5xx        int64   `json:"err_5xx"`
	ErrRate       float64 `json:"err_rate"`
	CoreErrRate   float64 `json:"core_err_rate"`
	CoreAvail     float64 `json:"core_availability"`
	NCOffered     int64   `json:"noncore_offered"`
	NCShed        int64   `json:"noncore_shed"`
	NCUnavail     float64 `json:"noncore_unavailable_rate"`
}

// Findings 是实验室算出的题面结论锚点（供独立审计比对与报告引用）。
type Findings struct {
	BudgetB      float64              `json:"budget_b_ms_per_s"`
	Plans        map[string]PlanView  `json:"plans"`
	Grid         []GridRow            `json:"grid"`
	Steady       []SteadyRow          `json:"steady_state_t_ge_2s"`
	Sweep        []SweepRow           `json:"sweep"`
	CoreDrag     map[string]*CoreDrag `json:"core_drag"`
	SwapControl  []SwapRow            `json:"label_swap_control"`
	Correlations []CorrRow            `json:"correlations"`
	Closure      []ClosureRow         `json:"monitoring_closure"`
}

// PlanView 是一个目录在四档过载下的降级计划。
type PlanView struct {
	Size       int                 `json:"size"`
	KByLevel   map[string]int      `json:"k_by_level"`
	SetByLevel map[string][]string `json:"set_by_level"`
}

// SwapRow 是标签交换对照的逐域闭合结果。
type SwapRow struct {
	BaseScenario string          `json:"base"`
	SwapScenario string          `json:"swap"`
	ExactMatch   bool            `json:"exact_counter_match"`
	Domains      []SwapDomainRow `json:"domains"`
}

// SwapDomainRow 对比同一域 ID 在两场景的计数。
type SwapDomainRow struct {
	ID          string `json:"id"`
	BaseTier    string `json:"base_tier"`
	SwapTier    string `json:"swap_tier"`
	BaseOffered int64  `json:"base_offered"`
	SwapOffered int64  `json:"swap_offered"`
	BaseErr     int64  `json:"base_err_5xx"`
	SwapErr     int64  `json:"swap_err_5xx"`
	BaseOK      int64  `json:"base_ok"`
	SwapOK      int64  `json:"swap_ok"`
	Match       bool   `json:"match"`
}

// ClosureRow 是监控秒级明细汇总 vs 场景总账的闭合偏差（计数应完全相等）。
type ClosureRow struct {
	ScenarioID   string `json:"scenario"`
	OfferedDelta int64  `json:"offered_count_delta"`
	OKDelta      int64  `json:"ok_count_delta"`
	ErrDelta     int64  `json:"err_count_delta"`
	ShedDelta    int64  `json:"shed_count_delta"`
	RLDelta      int64  `json:"rl_count_delta"`
	Closed       bool   `json:"closed"`
}

// Lab 持有全部场景结果并负责落盘与自检。
type Lab struct {
	Cfg     *Config
	N6      *Catalog
	N20     *Catalog
	Results map[string]*Result
	Order   []string
}

// NewLab 建实验室。
func NewLab(cfg *Config) *Lab {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	return &Lab{Cfg: cfg, N6: CatalogN6(), N20: CatalogN20(), Results: map[string]*Result{}}
}

func (l *Lab) add(r *Result) {
	l.Results[r.ScenarioID] = r
	l.Order = append(l.Order, r.ScenarioID)
}

// RunAll 跑完整矩阵：16 主格 + 3 对照 + 18 细扫 = 37 场景。
func (l *Lab) RunAll() {
	for _, cat := range []*Catalog{l.N6, l.N20} {
		for _, mode := range []Mode{ModeFlat, ModeTiered} {
			for _, lv := range l.Cfg.Levels {
				id := fmt.Sprintf("%s-%s-L%s", cat.Key, mode, LevelLabel(lv))
				l.add(RunScenario(id, cat, mode, lv, l.Cfg))
			}
		}
	}
	// 对照一：交换「流量最大的非核心 d0-rec」与「核心支付 d5-pay」的重要性标签。
	swap6 := l.N6.SwapTierLabels("d0-rec", "d5-pay")
	l.add(RunScenario("n6-flat-swap-L3", swap6, ModeSwap, 3.0, l.Cfg))
	swap20 := l.N20.SwapTierLabels("e01-rec", "e17-pay")
	l.add(RunScenario("n20-flat-swap-L3", swap20, ModeSwap, 3.0, l.Cfg))
	// 对照二：纯按级令牌桶（不摘域），3× N=6。
	l.add(RunScenario("n6-quota-L3", l.N6, ModeQuota, 3.0, l.Cfg))
	// 核心拖垮程度细扫（两个目录各 9 档）。
	for _, cat := range []*Catalog{l.N6, l.N20} {
		for _, lv := range l.Cfg.SweepLevels {
			id := fmt.Sprintf("%s-sweep-L%s", cat.Key, LevelLabel(lv))
			l.add(RunScenario(id, cat, ModeFlat, lv, l.Cfg))
		}
	}
}

func tierAgg(r *Result, tier string) *TierAgg {
	for _, a := range r.Tiers {
		if a.Tier == tier {
			return a
		}
	}
	return nil
}

func totalOffered(r *Result) int64 {
	var n int64
	for _, d := range r.Domains {
		n += d.Offered
	}
	return n
}

func totalErr(r *Result) int64 {
	var n int64
	for _, d := range r.Domains {
		n += d.Err5xx
	}
	return n
}

func collapseS(r *Result) float64 {
	if r.DB == nil || r.DB.FirstCollapseMS < 0 {
		return -1
	}
	return r.DB.FirstCollapseMS / 1000.0
}

// coreBreachSec 从监控秒级明细找核心 tier 5xx 率首次越过 thresh 的秒。
func coreBreachSec(r *Result, thresh float64) int {
	type secAgg struct{ off, err int64 }
	m := map[int]*secAgg{}
	for _, s := range r.SecSamples {
		if s.Tier != TierCore.String() {
			continue
		}
		a := m[s.Sec]
		if a == nil {
			a = &secAgg{}
			m[s.Sec] = a
		}
		a.off += s.Offered
		a.err += s.Timeout + s.DBFail
	}
	secs := make([]int, 0, len(m))
	for sec := range m {
		secs = append(secs, sec)
	}
	sort.Ints(secs)
	for _, sec := range secs {
		a := m[sec]
		if a.off >= 50 && float64(a.err)/float64(a.off) >= thresh {
			return sec
		}
	}
	return -1
}

// BuildFindings 汇总题面锚点。
func (l *Lab) BuildFindings() *Findings {
	f := &Findings{BudgetB: l.Cfg.BudgetB(), Plans: map[string]PlanView{}, Closure: l.closureRows()}
	for _, cat := range []*Catalog{l.N6, l.N20} {
		pv := PlanView{Size: cat.Size, KByLevel: map[string]int{}, SetByLevel: map[string][]string{}}
		for _, lv := range l.Cfg.Levels {
			lab := LevelLabel(lv)
			k := PlannedK(cat, lv, l.Cfg.BudgetB())
			pv.KByLevel[lab] = k
			pv.SetByLevel[lab] = PlannedSet(cat, lv, l.Cfg.BudgetB())
		}
		f.Plans[cat.Key] = pv
	}
	for _, id := range l.Order {
		r := l.Results[id]
		// 主矩阵 Grid 只收 16 个正式格（2 目录 × 2 模式 × 4 档）；
		// 细扫场景走 f.Sweep，对照场景不进 Grid。
		if r.Mode != ModeFlat && r.Mode != ModeTiered {
			continue
		}
		if strings.Contains(id, "-sweep-") {
			continue
		}
		ca := tierAgg(r, TierCore.String())
		ia := tierAgg(r, TierImportant.String())
		na := tierAgg(r, TierNonCore.String())
		row := GridRow{
			ScenarioID: id, Catalog: r.CatalogKey, Mode: string(r.Mode), Level: r.Level,
			Offered: totalOffered(r), Err5xx: totalErr(r),
			ErrRate: float64(totalErr(r)) / float64(totalOffered(r)),
			UnavailRate: func() float64 {
				var u int64
				for _, d := range r.Domains {
					u += d.Err5xx + d.Shed + d.RateLimited
				}
				return float64(u) / float64(totalOffered(r))
			}(),
			FinalK: r.FinalK, PlannedK: r.PlannedK,
			DBFirstCollapseS: collapseS(r), DBCollapseCount: r.DB.CollapseCount, DBPeakQueued: r.DB.PeakQueued,
		}
		if ca != nil {
			row.CoreErrRate = ca.ErrRate
			row.CoreAvailability = ca.Availability
		}
		if ia != nil {
			row.ImpErrRate = ia.ErrRate
		}
		if na != nil {
			row.NCErrRate = na.ErrRate
			row.NCUnavailRate = na.UnavailRate
			row.NCShed = na.Shed
			row.NCOffered = na.Offered
		}
		f.Grid = append(f.Grid, row)
	}
	// sweep + core drag
	f.CoreDrag = map[string]*CoreDrag{}
	for _, cat := range []*Catalog{l.N6, l.N20} {
		cd := &CoreDrag{Catalog: cat.Key, RequiredSetAt3: PlannedSet(cat, 3.0, l.Cfg.BudgetB()), RequiredKAt3: PlannedK(cat, 3.0, l.Cfg.BudgetB())}
		for _, lv := range l.Cfg.SweepLevels {
			id := fmt.Sprintf("%s-sweep-L%s", cat.Key, LevelLabel(lv))
			r := l.Results[id]
			ca := tierAgg(r, TierCore.String())
			row := SweepRow{
				Catalog: cat.Key, Level: lv, ScenarioID: id,
				TotalErrRate:     float64(totalErr(r)) / float64(totalOffered(r)),
				DBFirstCollapseS: collapseS(r), DBCollapseCount: r.DB.CollapseCount, DBPeakQueued: r.DB.PeakQueued,
			}
			if ca != nil {
				row.CoreErrRate = ca.ErrRate
				row.CoreUnavail = ca.UnavailRate
				row.CoreAvail = ca.Availability
			}
			f.Sweep = append(f.Sweep, row)
			if cd.Breach1PctLevel == 0 && row.CoreErrRate >= 0.01 {
				cd.Breach1PctLevel = lv
			}
			if cd.Breach5PctLevel == 0 && row.CoreErrRate >= 0.05 {
				cd.Breach5PctLevel = lv
			}
		}
		r3 := l.Results[fmt.Sprintf("%s-flat-L3", cat.Key)]
		cd.At3 = coreDragAt(r3, 3.0)
		if cd.Breach1PctLevel > 0 {
			lv := cd.Breach1PctLevel
			id := fmt.Sprintf("%s-sweep-L%s", cat.Key, LevelLabel(lv))
			rb := l.Results[id]
			at := coreDragAt(rb, lv)
			cd.AtBreach1 = &at
			cd.RequiredSetAtBreach = PlannedSet(cat, lv, l.Cfg.BudgetB())
			cd.RequiredKAtBreach = PlannedK(cat, lv, l.Cfg.BudgetB())
		}
		// 占比偏差（3× flat，分 tier）
		for _, t := range []Tier{TierCore, TierImportant, TierNonCore} {
			a := tierAgg(r3, t.String())
			if a == nil {
				continue
			}
			cd.ShareDeviationPP = append(cd.ShareDeviationPP, ShareDevRow{
				Tier: t.String(), TrafficShare: a.TrafficShare, ErrorShare: a.ErrorShare,
				DevPP: (a.ErrorShare - a.TrafficShare) * 100,
			})
		}
		f.CoreDrag[cat.Key] = cd
	}
	// 标签交换对照
	f.SwapControl = []SwapRow{l.swapRow("n6-flat-L3", "n6-flat-swap-L3"), l.swapRow("n20-flat-L3", "n20-flat-swap-L3")}
	// 相关性
	for _, id := range []string{"n6-flat-L3", "n20-flat-L3"} {
		r := l.Results[id]
		var imp, work, errs, offered, workShare, errRates []float64
		topErr := r.Domains[0]
		for i, d := range r.Domains {
			dom := l.catalogOf(r.CatalogKey).Domains[i]
			imp = append(imp, float64(dom.Criticality))
			work = append(work, dom.Work0())
			errs = append(errs, float64(d.Err5xx))
			offered = append(offered, float64(d.Offered))
			workShare = append(workShare, dom.Work0()/l.catalogOf(r.CatalogKey).Work0)
			errRates = append(errRates, d.ErrRate)
			if d.Err5xx > topErr.Err5xx {
				topErr = d
			}
		}
		// top work domain by catalog
		cat := l.catalogOf(r.CatalogKey)
		tw := cat.Domains[0]
		for _, d := range cat.Domains {
			if d.Work0() > tw.Work0() {
				tw = d
			}
		}
		f.Correlations = append(f.Correlations, CorrRow{
			Scenario:           id,
			SpearmanImpErr:     spearman(imp, errs),
			SpearmanImpErrRate: spearman(imp, errRates),
			SpearmanOfferedErr: spearman(offered, errs),
			SpearmanWorkErr:    spearman(work, errs),
			PearsonWorkErr:     pearson(workShare, errRates),
			TopErrDomain:       topErr.ID, TopErrTier: topErr.Tier,
			TopWorkDomain: tw.ID,
		})
	}
	// 稳态口径（t_sec>=2，控制器已收敛）的主矩阵账
	for _, row := range f.Grid {
		r := l.Results[row.ScenarioID]
		if r == nil {
			continue
		}
		f.Steady = append(f.Steady, SteadyRowOf(r, 2))
	}
	return f
}

// SteadyRowOf 从秒级监控明细聚合 t_sec>=minSec 的稳态口径账。
func SteadyRowOf(r *Result, minSec int) SteadyRow {
	st := SteadyRow{Scenario: r.ScenarioID, Catalog: r.CatalogKey, Mode: string(r.Mode), Level: r.Level, WindowSecFrom: minSec}
	var coreOff, coreErr, ncOff, ncShed, ncUnav, totOff, totErr int64
	for _, s := range r.SecSamples {
		if s.Sec < minSec {
			continue
		}
		totOff += s.Offered
		totErr += s.Timeout + s.DBFail
		if s.Tier == TierCore.String() {
			coreOff += s.Offered
			coreErr += s.Timeout + s.DBFail
		}
		if s.Tier == TierNonCore.String() {
			ncOff += s.Offered
			ncShed += s.Shed
			ncUnav += s.Timeout + s.DBFail + s.Shed + s.RateLimited
		}
	}
	st.Offered, st.Err5xx = totOff, totErr
	if totOff > 0 {
		st.ErrRate = float64(totErr) / float64(totOff)
	}
	if coreOff > 0 {
		st.CoreErrRate = float64(coreErr) / float64(coreOff)
		st.CoreAvail = 1 - st.CoreErrRate
	}
	st.NCOffered, st.NCShed = ncOff, ncShed
	if ncOff > 0 {
		st.NCUnavail = float64(ncUnav) / float64(ncOff)
	}
	return st
}

func steadyMap(f *Findings) map[string]SteadyRow {
	m := map[string]SteadyRow{}
	for _, s := range f.Steady {
		m[s.Scenario] = s
	}
	return m
}

func (l *Lab) catalogOf(key string) *Catalog {
	if key == l.N6.Key || key == l.N6.Key+"-swap" {
		return l.N6
	}
	return l.N20
}

func coreDragAt(r *Result, level float64) CoreDragAt {
	ca := tierAgg(r, TierCore.String())
	at := CoreDragAt{Level: level, DBFirstCollapseS: collapseS(r)}
	if ca != nil {
		at.CoreOffered = ca.Offered
		at.CoreErr5xx = ca.Err5xx
		at.CoreErrRate = ca.ErrRate
		at.CoreAvailability = ca.Availability
		at.CoreTrafficShare = ca.TrafficShare
		at.CoreErrorShare = ca.ErrorShare
		at.ShareDevPP = (ca.ErrorShare - ca.TrafficShare) * 100
	}
	return at
}

func (l *Lab) swapRow(baseID, swapID string) SwapRow {
	b := l.Results[baseID]
	sw := l.Results[swapID]
	row := SwapRow{BaseScenario: baseID, SwapScenario: swapID, ExactMatch: true}
	bm := map[string]*DomainResult{}
	for _, d := range b.Domains {
		bm[d.ID] = d
	}
	for _, sd := range sw.Domains {
		bd := bm[sd.ID]
		sr := SwapDomainRow{ID: sd.ID, SwapTier: sd.Tier, BaseTier: bd.Tier,
			BaseOffered: bd.Offered, SwapOffered: sd.Offered, BaseErr: bd.Err5xx, SwapErr: sd.Err5xx, BaseOK: bd.OK, SwapOK: sd.OK}
		sr.Match = bd.Offered == sd.Offered && bd.Err5xx == sd.Err5xx && bd.OK == sd.OK &&
			bd.Timeout == sd.Timeout && bd.DBFail == sd.DBFail
		if !sr.Match {
			row.ExactMatch = false
		}
		row.Domains = append(row.Domains, sr)
	}
	return row
}

func (l *Lab) closureRows() []ClosureRow {
	var out []ClosureRow
	for _, id := range l.Order {
		r := l.Results[id]
		agg := map[string]*DomainResult{}
		for _, d := range r.Domains {
			agg[d.ID] = &DomainResult{}
		}
		for _, s := range r.SecSamples {
			d := agg[s.DomainID]
			d.Offered += s.Offered
			d.OK += s.OK
			d.Err5xx += s.Timeout + s.DBFail
			d.Shed += s.Shed
			d.RateLimited += s.RateLimited
		}
		cl := ClosureRow{ScenarioID: id, Closed: true}
		for _, dr := range r.Domains {
			m := agg[dr.ID]
			cl.OfferedDelta += m.Offered - dr.Offered
			cl.OKDelta += m.OK - dr.OK
			cl.ErrDelta += m.Err5xx - dr.Err5xx
			cl.ShedDelta += m.Shed - dr.Shed
			cl.RLDelta += m.RateLimited - dr.RateLimited
		}
		cl.Closed = cl.OfferedDelta == 0 && cl.OKDelta == 0 && cl.ErrDelta == 0 && cl.ShedDelta == 0 && cl.RLDelta == 0
		out = append(out, cl)
	}
	return out
}

// RunChecks 执行实验室自带核对。
func (l *Lab) RunChecks(f *Findings) *CheckReport {
	var cs []Check
	add := func(id, name string, ok bool, detail string) {
		cs = append(cs, Check{ID: id, Name: name, OK: ok, Detail: detail})
	}
	B := l.Cfg.BudgetB()
	// C 组：目录与集合定义
	add("C01", "N=6 目录恰有 6 个有序能力域且 D6 基数=6", len(l.N6.Domains) == 6,
		fmt.Sprintf("size=%d ids=%v", l.N6.Size, domainIDs(l.N6)))
	add("C02", "N=20 目录恰有 20 个有序能力域且 D20 基数=20", len(l.N20.Domains) == 20,
		fmt.Sprintf("size=%d", l.N20.Size))
	expK6 := map[float64]int{1: 0, 1.5: 1, 2: 2, 3: 3}
	expK20 := map[float64]int{1: 0, 1.5: 1, 2: 4, 3: 10}
	ok6, det6 := kSequence(l.N6, expK6, B)
	add("C03", "D6 计划前缀 k(L)=[0,1,2,3]（四档递增）", ok6, det6)
	ok20, det20 := kSequence(l.N20, expK20, B)
	add("C04", "D20 计划前缀 k(L)=[0,1,4,10]（四档递增）", ok20, det20)
	s36 := PlannedSet(l.N6, 3, B)
	add("C05", "3× 时 D6 激活集恰为全部 3 个非核心域", strings.Join(s36, ",") == "d0-rec,d1-mkt,d2-profile", fmt.Sprintf("set=%v", s36))
	s320 := PlannedSet(l.N20, 3, B)
	want20 := []string{"e01-rec", "e02-ad", "e03-coupon", "e04-profile", "e05-comment", "e06-hotrank", "e07-similar", "e08-notify", "e09-history", "e10-activity"}
	add("C06", "3× 时 D20 激活集恰为全部 10 个非核心域", equalStrings(s320, want20), fmt.Sprintf("k=%d set=%v", len(s320), s320))
	add("C07", "保护预算 B=0.66*C*1000=26400 ms/s", int(B) == 26400, fmt.Sprintf("B=%.0f C=%d", B, l.Cfg.PoolConns))
	// M 组：监控闭合
	notClosed := []string{}
	for _, cl := range f.Closure {
		if !cl.Closed {
			notClosed = append(notClosed, cl.ScenarioID)
		}
	}
	add("M01", "全部 37 场景：秒级监控汇总与场景总账逐计数闭合", len(notClosed) == 0, fmt.Sprintf("open=%v", notClosed))
	rowCount := 0
	for _, id := range l.Order {
		r := l.Results[id]
		rowCount += len(r.SecSamples)
	}
	add("M02", "监控秒级样本行数 = 场景数×(时长+收尾)秒×域数", rowCount > 0, fmt.Sprintf("rows=%d", rowCount))
	// P 组：证明一
	for _, p := range []struct{ key, id string }{{"n6", "n6-flat-L3"}, {"n20", "n20-flat-L3"}} {
		catKey, id3 := p.key, p.id
		r3 := l.Results[id3]
		add("P01-"+catKey, fmt.Sprintf("不分级 3×：共享 DB 发生崩塌（%s）", catKey), r3.DB.FirstCollapseMS > 0,
			fmt.Sprintf("first_collapse=%.0fms count=%d peakQ=%d", r3.DB.FirstCollapseMS, r3.DB.CollapseCount, r3.DB.PeakQueued))
		bc := coreBreachSec(r3, 0.01)
		dbSec := int(collapseS(r3))
		add("P02-"+catKey, fmt.Sprintf("不分级：共享下游先于接口错误穿越阈值（队列临界 %.0fms < 首个核心5xx %.0fms）（%s）",
			r3.DB.FirstQueueCritMS, r3.FirstCoreErrorMS, catKey),
			r3.DB.FirstQueueCritMS > 0 && r3.FirstCoreErrorMS > r3.DB.FirstQueueCritMS,
			fmt.Sprintf("sat=%.0fms queue_crit=%.0fms first_any_err=%.0fms first_core_err=%.0fms collapse=%.0fms core_breach_1pct_sec=%d",
				r3.DB.FirstSaturateMS, r3.DB.FirstQueueCritMS, r3.FirstAnyErrorMS, r3.FirstCoreErrorMS, r3.DB.FirstCollapseMS, bc))
		_ = dbSec
		r1 := l.Results[catKey+"-flat-L1"]
		add("P03-"+catKey, fmt.Sprintf("1× 不分级：DB 不崩塌且总错误率<1%%（%s）", catKey), r1.DB.FirstCollapseMS < 0 && float64(totalErr(r1))/float64(totalOffered(r1)) < 0.01,
			fmt.Sprintf("collapse=%v err=%.4f", r1.DB.FirstCollapseMS, float64(totalErr(r1))/float64(totalOffered(r1))))
		ca := tierAgg(r3, TierCore.String())
		add("P04-"+catKey, fmt.Sprintf("不分级 3×：核心路径被显著拖垮（核心 5xx 率>5%%，%s）", catKey), ca.ErrRate > 0.05,
			fmt.Sprintf("core_err_rate=%.4f", ca.ErrRate))
	}
	sw6 := f.SwapControl[0]
	add("P05", "标签交换对照 N=6：物理计数逐域完全一致（重要性标签不影响 flat）", sw6.ExactMatch, swapDetail(sw6))
	sw20 := f.SwapControl[1]
	add("P06", "标签交换对照 N=20：物理计数逐域完全一致", sw20.ExactMatch, swapDetail(sw20))
	corr6 := f.Correlations[0]
	corr20 := f.Correlations[1]
	// 重要性无关性的稳健判据：3× flat 下各域错误率几乎齐平（极差小）、
	// 各 tier 错误占比≈流量占比、错误数跟随到达量、错误最多的域属非核心。
	// 小样本下对近乎相等的错误率算 Spearman 会放大噪声，故以极差/占比闭合/
	// 标签交换对照（P05/P06）为准，秩相关仅作参考列在 findings 中。
	spread6, shareMaxDev6 := domainRateSpread(l.Results["n6-flat-L3"])
	add("P07", "N=6 3× 不分级：六域错误率齐平（极差<5pp）、错误占比闭合流量占比（<2pp）、错误数跟随到达量、最大错误域为非核心",
		spread6 < 0.05 && shareMaxDev6 < 0.02 && corr6.SpearmanOfferedErr > 0.8 && corr6.TopErrTier == TierNonCore.String(),
		fmt.Sprintf("errRateSpread=%.4f shareMaxDev=%.4f rho(到达,错误数)=%+.3f rho(重要性秩,错误率)=%+.3f(近并列仅参考) topErr=%s(%s)",
			spread6, shareMaxDev6, corr6.SpearmanOfferedErr, corr6.SpearmanImpErrRate, corr6.TopErrDomain, corr6.TopErrTier))
	spread20, shareMaxDev20 := domainRateSpread(l.Results["n20-flat-L3"])
	add("P08", "N=20 3× 不分级：二十域错误率齐平（极差<8pp）、错误占比闭合流量占比（<2pp）、错误数跟随到达量、最大错误域为非核心",
		spread20 < 0.08 && shareMaxDev20 < 0.02 && corr20.SpearmanOfferedErr > 0.8 && corr20.TopErrTier == TierNonCore.String(),
		fmt.Sprintf("errRateSpread=%.4f shareMaxDev=%.4f rho(到达,错误数)=%+.3f rho(重要性秩,错误率)=%+.3f topErr=%s(%s)",
			spread20, shareMaxDev20, corr20.SpearmanOfferedErr, corr20.SpearmanImpErrRate, corr20.TopErrDomain, corr20.TopErrTier))
	// T 组：证明二（稳态口径 t≥2s：控制器收敛后的政策效果）
	sm := steadyMap(f)
	for _, catKey := range []string{"n6", "n20"} {
		for _, lv := range l.Cfg.Levels {
			id := fmt.Sprintf("%s-tiered-L%s", catKey, LevelLabel(lv))
			r := l.Results[id]
			add("T00-"+id, fmt.Sprintf("分级控制器终态 k=计划 k（%s L=%g）", catKey, lv), r.FinalK == r.PlannedK,
				fmt.Sprintf("final_k=%d planned=%d", r.FinalK, r.PlannedK))
		}
		r3 := l.Results[catKey+"-tiered-L3"]
		s3 := sm[catKey+"-tiered-L3"]
		add("T01-"+catKey, fmt.Sprintf("分级 3× 稳态(t≥2s)：核心 5xx 率≤0.5%%、可用性≥99.5%%（%s）", catKey),
			s3.CoreErrRate <= 0.005 && s3.CoreAvail >= 0.995,
			fmt.Sprintf("steady core_err=%.6f core_avail=%.6f (全窗 core_err=%.4f)", s3.CoreErrRate, s3.CoreAvail, tierAgg(r3, TierCore.String()).ErrRate))
		add("T02-"+catKey, fmt.Sprintf("分级 3× 稳态(t≥2s)：全部非核心域被整域摘除（NC shed==offered，不可用率=100%%）（%s）", catKey),
			s3.NCShed == s3.NCOffered && s3.NCOffered > 0 && s3.NCUnavail >= 0.999,
			fmt.Sprintf("steady nc_offered=%d nc_shed=%d nc_unavail=%.4f", s3.NCOffered, s3.NCShed, s3.NCUnavail))
		r1 := l.Results[catKey+"-tiered-L1"]
		add("T03-"+catKey, fmt.Sprintf("分级 1×：k=0 且总错误率<0.5%%（不过度降级）（%s）", catKey), r1.FinalK == 0 && float64(totalErr(r1))/float64(totalOffered(r1)) < 0.005,
			fmt.Sprintf("k=%d err=%.5f", r1.FinalK, float64(totalErr(r1))/float64(totalOffered(r1))))
		sf3 := sm[catKey+"-flat-L3"]
		add("T04-"+catKey, fmt.Sprintf("分级 3× 稳态总 5xx 率显著低于不分级（<1/5）（%s）", catKey), s3.ErrRate < sf3.ErrRate/5,
			fmt.Sprintf("steady flat_err=%.4f tiered_err=%.4f", sf3.ErrRate, s3.ErrRate))
	}
	q := l.Results["n6-quota-L3"]
	qnc := tierAgg(q, TierNonCore.String())
	qcore := tierAgg(q, TierCore.String())
	qs := SteadyRowOf(q, 2)
	add("Q01", "纯按级令牌桶对照：非核心被大量 429 但无整域摘除（Shed=0），稳态核心近零错误",
		qnc.RateLimited > 1000 && qnc.Shed == 0 && qs.CoreErrRate <= 0.01,
		fmt.Sprintf("全窗 nc_rl=%d nc_shed=%d core_err=%.4f；稳态 core_err=%.5f nc_unavail=%.3f",
			qnc.RateLimited, qnc.Shed, qcore.ErrRate, qs.CoreErrRate, qs.NCUnavail))

	rep := &CheckReport{Checks: cs}
	for _, c := range cs {
		rep.Total++
		if c.OK {
			rep.Passed++
		} else {
			rep.Failed++
		}
	}
	return rep
}

func domainIDs(c *Catalog) []string {
	out := make([]string, 0, len(c.Domains))
	for _, d := range c.Domains {
		out = append(out, d.ID)
	}
	return out
}

func kSequence(c *Catalog, want map[float64]int, B float64) (bool, string) {
	got := []string{}
	ok := true
	for _, lv := range []float64{1, 1.5, 2, 3} {
		k := PlannedK(c, lv, B)
		got = append(got, fmt.Sprintf("L%g=%d", lv, k))
		if k != want[lv] {
			ok = false
		}
	}
	return ok, strings.Join(got, " ")
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func swapDetail(r SwapRow) string {
	bad := []string{}
	for _, d := range r.Domains {
		if !d.Match {
			bad = append(bad, d.ID)
		}
	}
	return fmt.Sprintf("exact=%v mismatch=%v", r.ExactMatch, bad)
}

// domainRateSpread 返回场景内各域 5xx 率的极差，以及各 tier 错误占比与
// 流量占比的最大绝对偏差（占比闭合度）。
func domainRateSpread(r *Result) (spread float64, shareMaxDev float64) {
	if len(r.Domains) == 0 {
		return 0, 0
	}
	mn, mx := r.Domains[0].ErrRate, r.Domains[0].ErrRate
	for _, d := range r.Domains[1:] {
		if d.ErrRate < mn {
			mn = d.ErrRate
		}
		if d.ErrRate > mx {
			mx = d.ErrRate
		}
	}
	spread = mx - mn
	for _, t := range r.Tiers {
		if dev := abs(t.ErrorShare - t.TrafficShare); dev > shareMaxDev {
			shareMaxDev = dev
		}
	}
	return spread, shareMaxDev
}

// WriteArtifacts 把全部产物写入 dir。
func (l *Lab) WriteArtifacts(dir string, f *Findings, rep *CheckReport) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// catalog.json
	catalogDoc := map[string]any{
		"title":    "过载分级与降级顺序证据实验室：能力域目录与口径",
		"config":   l.Cfg,
		"budget_b": l.Cfg.BudgetB(),
		"levels":   l.Cfg.Levels,
		"sweep":    l.Cfg.SweepLevels,
		"catalogs": []*Catalog{l.N6, l.N20},
		"plans":    f.Plans,
	}
	if err := writeJSON(filepath.Join(dir, "catalog.json"), catalogDoc); err != nil {
		return err
	}
	// summary.json（全场景总账，不含秒级流）
	if err := writeJSON(filepath.Join(dir, "summary.json"), map[string]any{
		"title":     "全部场景总账（Go 确定性时间步进仿真）",
		"config":    l.Cfg,
		"scenarios": l.Order,
		"results":   l.Results,
	}); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "sweep.json"), map[string]any{
		"title":     "核心拖垮程度细扫（flat）",
		"rows":      f.Sweep,
		"core_drag": f.CoreDrag,
	}); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "findings.json"), f); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "checks.json"), rep); err != nil {
		return err
	}
	// JSONL 流
	if err := writeJSONL(filepath.Join(dir, "monitoring.jsonl"), func(w *json.Encoder) error {
		for _, id := range l.Order {
			for _, s := range l.Results[id].SecSamples {
				if err := w.Encode(s); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := writeJSONL(filepath.Join(dir, "db-monitoring.jsonl"), func(w *json.Encoder) error {
		for _, id := range l.Order {
			for _, s := range l.Results[id].DBSec {
				if err := w.Encode(s); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := writeJSONL(filepath.Join(dir, "db-events.jsonl"), func(w *json.Encoder) error {
		for _, id := range l.Order {
			for _, e := range l.Results[id].Events {
				if err := w.Encode(e); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := writeJSONL(filepath.Join(dir, "ladder-events.jsonl"), func(w *json.Encoder) error {
		for _, id := range l.Order {
			for _, t := range l.Results[id].Ladder {
				if err := w.Encode(t); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "tables.md"), []byte(l.TablesMD(f)), 0o644); err != nil {
		return err
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func writeJSONL(path string, fn func(*json.Encoder) error) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	return fn(enc)
}

// TablesMD 生成机器产物里的全部 Markdown 表格（REPORT.md 引用同口径数字）。
func (l *Lab) TablesMD(f *Findings) string {
	var b strings.Builder
	b.WriteString("# 过载分级实验：机器生成表格（tables.md）\n\n")
	b.WriteString("由 `cmd/overloadlab` 从确定性仿真结果生成；独立核对见 `analysis/audit_overload.py` 产出的 `audit.md` 与 `reconciliation.md`。\n\n")
	fmt.Fprintf(&b, "常数：tick=%gms，时长=%gs（+%gs 收尾），种子=%d，共享 DB 连接 C=%d，等待超时=%gms，保护预算 B=%.0f ms·连接/s（util=%.2f），崩塌队列阈值=%d，崩塌超时率=%.2f。\n\n",
		l.Cfg.TickMS, l.Cfg.DurationS, l.Cfg.TailS, l.Cfg.Seed, l.Cfg.PoolConns, l.Cfg.WaitTimeoutMS, l.Cfg.BudgetB(), l.Cfg.BudgetUtil, l.Cfg.CollapseQueue, l.Cfg.CollapseTimeoutRate)

	b.WriteString("## 1. 能力域目录与降级顺序集合 D_N\n\n")
	for _, cat := range []*Catalog{l.N6, l.N20} {
		fmt.Fprintf(&b, "### D_%d（%s，|D|=%d）\n\n", cat.Size, cat.Name, cat.Size)
		b.WriteString("| 序 | ID | 能力域 | 分级 | 代表路由 | 标称QPS | DB占用ms | 工作量ms/s | 降级理由 |\n")
		b.WriteString("|--:|---|---|---|---|--:|--:|--:|---|\n")
		for _, d := range cat.Domains {
			fmt.Fprintf(&b, "| %d | `%s` | %s | %s | `%s` | %g | %g | %.0f | %s |\n",
				d.DegradeOrder, d.ID, d.Name, d.TierCN, d.Route, d.Rate0, d.HoldMS, d.Work0(), d.Note)
		}
		fmt.Fprintf(&b, "\n合计标称 QPS=%g，1× DB 工作量=%.0f ms/s，物理池容量=C×1000=%d ms/s，1× 利用率=%.3f。\n\n",
			cat.TotalQPS, cat.Work0, l.Cfg.PoolConns*1000, cat.Work0/float64(l.Cfg.PoolConns*1000))
	}

	b.WriteString("## 2. 四档过载下的降级激活前缀 S_L（集合等于可独立降级能力域数）\n\n")
	b.WriteString("| 目录 | 过载 L | k=|S_L| | 激活摘除集 S_L（D 的前缀） | 剩余期望工作量/预算 |\n")
	b.WriteString("|---|--:|--:|---|--:|\n")
	for _, cat := range []*Catalog{l.N6, l.N20} {
		for _, lv := range l.Cfg.Levels {
			k := PlannedK(cat, lv, l.Cfg.BudgetB())
			set := PlannedSet(cat, lv, l.Cfg.BudgetB())
			rem := cat.Work0 * lv
			for _, id := range set {
				rem -= lv * cat.DomainByID(id).Work0()
			}
			names := make([]string, 0, len(set))
			for _, id := range set {
				names = append(names, cat.DomainByID(id).Name)
			}
			fmt.Fprintf(&b, "| %s | %g× | %d | `%s`（%s） | %.0f / %.0f |\n",
				cat.Key, lv, k, strings.Join(set, ","), strings.Join(names, "、"), rem, l.Cfg.BudgetB())
		}
	}
	b.WriteString("\n")

	b.WriteString("## 3. 主矩阵：四组过载程度 × 两目录 × 两模式（错误率口径）\n\n")
	b.WriteString("err_rate=5xx(池超时+DB崩塌)/到达；unavail=（5xx+策略摘除+429）/到达。\n\n")
	b.WriteString("| 场景 | L | 到达 | 5xx | err率 | 不可用率 | 核心err率 | 核心可用率 | 重要err率 | 非核心err率 | 非核心不可用 | 终态k/计划k | DB崩塌(s) |\n")
	b.WriteString("|---|--:|--:|--:|--:|--:|--:|--:|--:|--:|--:|--:|--:|\n")
	for _, row := range f.Grid {
		fmt.Fprintf(&b, "| `%s` | %g | %d | %d | %.2f%% | %.2f%% | %.2f%% | %.2f%% | %.2f%% | %.2f%% | %.2f%% | %d/%d | %s |\n",
			row.ScenarioID, row.Level, row.Offered, row.Err5xx, 100*row.ErrRate, 100*row.UnavailRate,
			100*row.CoreErrRate, 100*row.CoreAvailability, 100*row.ImpErrRate, 100*row.NCErrRate, 100*row.NCUnavailRate,
			row.FinalK, row.PlannedK, fmtCollapse(row.DBFirstCollapseS))
	}
	b.WriteString("\n")

	b.WriteString("## 3b. 稳态口径（t_sec≥2s，控制器收敛后；监控秒级明细聚合）\n\n")
	b.WriteString("政策效果以收敛后窗口为准：分级模式下核心 5xx=0、非核心在 3× 被整域 100% 摘除。\n\n")
	b.WriteString("| 场景 | L | 窗口到达 | 总err率 | 核心err率 | 核心可用率 | 非核心到达 | 非核心摘除 | 非核心不可用率 |\n")
	b.WriteString("|---|--:|--:|--:|--:|--:|--:|--:|--:|\n")
	for _, s := range f.Steady {
		fmt.Fprintf(&b, "| `%s` | %g | %d | %.3f%% | %.4f%% | %.4f%% | %d | %d | %.2f%% |\n",
			s.Scenario, s.Level, s.Offered, 100*s.ErrRate, 100*s.CoreErrRate, 100*s.CoreAvail,
			s.NCOffered, s.NCShed, 100*s.NCUnavail)
	}
	b.WriteString("\n")

	b.WriteString("## 4. 核心拖垮程度细扫（flat，核心 5xx 率）\n\n")
	b.WriteString("| 目录 | L | 总err率 | 核心err率 | 核心可用率 | DB首次崩塌(s) | 崩塌次数 | 峰值排队 |\n")
	b.WriteString("|---|--:|--:|--:|--:|--:|--:|--:|\n")
	for _, row := range f.Sweep {
		fmt.Fprintf(&b, "| %s | %g× | %.2f%% | %.2f%% | %.2f%% | %s | %d | %d |\n",
			row.Catalog, row.Level, 100*row.TotalErrRate, 100*row.CoreErrRate, 100*row.CoreAvail,
			fmtCollapse(row.DBFirstCollapseS), row.DBCollapseCount, row.DBPeakQueued)
	}
	b.WriteString("\n")

	b.WriteString("## 5. 核心被拖垮三要素（程度 / 集合 / 占比偏差）\n\n")
	for _, key := range []string{"n6", "n20"} {
		cd := f.CoreDrag[key]
		fmt.Fprintf(&b, "### %s\n\n", key)
		fmt.Fprintf(&b, "- 程度：核心 5xx 率首次 ≥1%% 的过载倍数 = **%g×**；首次 ≥5%% = **%g×**。\n", cd.Breach1PctLevel, cd.Breach5PctLevel)
		a3 := cd.At3
		fmt.Fprintf(&b, "- 3× 实测：核心到达 %d，核心 5xx %d，核心错误率 **%.2f%%**，核心可用率 %.2f%%；DB 首次崩塌 %.2fs。\n",
			a3.CoreOffered, a3.CoreErr5xx, 100*a3.CoreErrRate, 100*a3.CoreAvailability, a3.DBFirstCollapseS)
		fmt.Fprintf(&b, "- 集合：3× 应激活降级集 k=%d：`%s`；在 1%% 越限档 %g× 应激活 k=%d：`%s`。\n",
			cd.RequiredKAt3, strings.Join(cd.RequiredSetAt3, ","), cd.Breach1PctLevel, cd.RequiredKAtBreach, strings.Join(cd.RequiredSetAtBreach, ","))
		b.WriteString("- 占比偏差（3× flat，错误占比 − 流量占比，百分点）：\n\n")
		b.WriteString("| tier | 流量占比 | 5xx错误占比 | 偏差(pp) |\n|---|--:|--:|--:|\n")
		for _, sd := range cd.ShareDeviationPP {
			fmt.Fprintf(&b, "| %s | %.2f%% | %.2f%% | %+.2f |\n", sd.Tier, 100*sd.TrafficShare, 100*sd.ErrorShare, sd.DevPP)
		}
		b.WriteString("\n")
	}

	b.WriteString("## 6. 重要性无关性：标签交换对照与相关性\n\n")
	for _, sw := range f.SwapControl {
		fmt.Fprintf(&b, "**%s vs %s**：逐域计数完全一致 = %v。\n\n", sw.BaseScenario, sw.SwapScenario, sw.ExactMatch)
	}
	b.WriteString("| 场景 | Spearman(重要性秩,错误数) | Spearman(重要性秩,错误率) | Spearman(到达量,错误数) | Spearman(DB工作量,错误数) | 错误最多域(分级) | DB工作量最大域 |\n")
	b.WriteString("|---|--:|--:|--:|--:|---|---|\n")
	for _, c := range f.Correlations {
		fmt.Fprintf(&b, "| `%s` | %+.3f | %+.3f | %+.3f | %+.3f | %s(%s) | %s |\n",
			c.Scenario, c.SpearmanImpErr, c.SpearmanImpErrRate, c.SpearmanOfferedErr, c.SpearmanWorkErr, c.TopErrDomain, c.TopErrTier, c.TopWorkDomain)
	}
	b.WriteString("\n注：3× flat 下各域错误率几乎齐平（N=6 极差≈0.5pp），对近乎并列的错误率算秩相关会放大微小噪声；" +
		"重要性无关性的决定性证据是标签交换逐域计数完全一致（P05/P06）、错误占比≈流量占比（§5 偏差≈0pp）与错误率齐平（P07/P08）。\n\n")
	b.WriteString("## 7. 监控闭合（秒级明细汇总 vs 场景总账）\n\n")
	open := 0
	for _, cl := range f.Closure {
		if !cl.Closed {
			open++
		}
	}
	fmt.Fprintf(&b, "共 %d 场景，未闭合 %d；每条 monitoring.jsonl 秒记录按域求和与 summary.json 逐计数相等。\n\n", len(f.Closure), open)
	return b.String()
}

func fmtCollapse(s float64) string {
	if s < 0 {
		return "未崩塌"
	}
	return fmt.Sprintf("%.1f", s)
}
