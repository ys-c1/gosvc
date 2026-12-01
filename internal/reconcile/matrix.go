package reconcile

import (
	"context"
	"math/rand"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Config 控制矩阵实验的时长与节奏。
type Config struct {
	// CellDuration 每个分组（一个速率×一个隔离级别）的写入持续时长。
	CellDuration time.Duration `json:"cell_duration_ns"`
	// EpisodeGap 两轮事故复现之间的间隔。
	EpisodeGap time.Duration `json:"episode_gap_ns"`
	// MinDelay/MaxDelay 模拟用户从"看列表第二页"到"点导出"的人工间隔，
	// 写入流在这段时间持续提交。
	MinDelay time.Duration `json:"min_human_delay_ns"`
	MaxDelay time.Duration `json:"max_human_delay_ns"`
	// ExportStepMin/Max 模拟导出事务内 COUNT 与明细 SELECT 两条语句之间的
	// 执行/取数间隔（真实导出中两条 SQL 之间有往返与处理开销）。
	ExportStepMin time.Duration `json:"export_step_min_ns"`
	ExportStepMax time.Duration `json:"export_step_max_ns"`
	// Seed 随机数种子，保证实验可复现。
	Seed int64 `json:"seed"`
}

// DefaultConfig 给出题目示例参数下的默认节奏：
// 写入速率 2 笔/秒与 20 笔/秒；隔离级别 RC 与 RR；每组约 4 秒。
func DefaultConfig() Config {
	return Config{
		CellDuration:  4 * time.Second,
		EpisodeGap:    200 * time.Millisecond,
		MinDelay:      60 * time.Millisecond,
		MaxDelay:      220 * time.Millisecond,
		ExportStepMin: 1 * time.Millisecond,
		ExportStepMax: 6 * time.Millisecond,
		Seed:          20261202,
	}
}

// Episode 是一轮"事故复现 + 对账核对"记录。
type Episode struct {
	Cell       int     `json:"cell"`
	Index      int     `json:"index"`
	RatePerSec float64 `json:"rate_per_sec"`
	Isolation  string  `json:"isolation"`

	// 列表侧：事务外自动提交读；总数与分页是两条独立语句。
	ListTotal       int64 `json:"list_total"`
	ListTotalCSN    int64 `json:"list_total_csn"`
	ListPageRows    int   `json:"list_page_rows"`
	ListPageFirstID int64 `json:"list_page_first_id"`
	ListPageCSN     int64 `json:"list_page_csn"`

	// 导出侧：事务内读，隔离级别为本组变量；总数与明细是两条语句。
	ExportTotal    int64 `json:"export_total"`
	ExportTotalCSN int64 `json:"export_total_csn"`
	ExportRows     int   `json:"export_rows"`
	ExportRowsCSN  int64 `json:"export_rows_csn"`

	// 核对：业务看到的差异笔数 vs 对账台账记录的区间提交笔数。
	ObservedDiff   int64 `json:"observed_diff"` // export_total - list_total
	LedgerDelta    int64 `json:"ledger_delta"`  // 台账 (list_total_csn, export_total_csn]
	Deviation      int64 `json:"deviation"`     // observed - ledger
	GapCheckMatch  bool  `json:"gap_check_match"`

	// 快照散布：集合四个查询所用 CSN 的极差（笔数）。
	SetSpread           int64 `json:"set_snapshot_spread"`
	ExportInternalDrift int64 `json:"export_internal_drift"` // (export_total_csn, export_rows_csn]

	// 同轮用规定姿势（整个集合一个 RR 事务）的对照结果。
	PinnedSpread      int64 `json:"pinned_set_spread"`
	PinnedHeadlineDiff int64 `json:"pinned_headline_diff"`
}

// CellSummary 是一个分组（速率×隔离级别）的汇总。
type CellSummary struct {
	Cell              int     `json:"cell"`
	RatePerSec        float64 `json:"rate_per_sec"`
	Isolation         string  `json:"isolation"`
	DurationMS        int64   `json:"duration_ms"`
	Episodes          int     `json:"episodes"`
	WriterCommits     int64   `json:"writer_commits"`
	DiffMin           int64   `json:"diff_min"`
	DiffMedian        float64 `json:"diff_median"`
	DiffMax           int64   `json:"diff_max"`
	DiffSum           int64   `json:"diff_sum"`
	LedgerMin         int64   `json:"ledger_min"`
	LedgerMedian      float64 `json:"ledger_median"`
	LedgerMax         int64   `json:"ledger_max"`
	MismatchEpisodes   int     `json:"mismatch_episodes"`
	MaxAbsDeviation   int64   `json:"max_abs_deviation"`
	ExportDriftRounds int     `json:"export_internal_drift_rounds"`
	MaxExportDrift    int64   `json:"max_export_internal_drift"`
	SetDriftRounds    int     `json:"set_spread_rounds"`
	MaxSetSpread      int64   `json:"max_set_spread"`
	PinnedRounds      int     `json:"pinned_rounds"`
	PinnedBadRounds   int     `json:"pinned_bad_rounds"`
	Verdict           string  `json:"verdict"`
}

// Mismatch 是"差异笔数与对账记录对不上"的明细，携带题目要求的
// 并发（速率）、隔离级别与笔数偏差。
type Mismatch struct {
	Kind             string  `json:"kind"`
	Cell             int     `json:"cell"`
	RatePerSec       float64 `json:"rate_per_sec"`
	Isolation        string  `json:"isolation"`
	Episode          int     `json:"episode"`
	ObservedDiff     int64   `json:"observed_diff"`
	ReconcileRecord  int64   `json:"reconcile_record_delta"`
	Deviation        int64   `json:"deviation"`
}

// DriftFinding 是按"集合必须同一快照"标准汇总的偏差发现
// （即集合内查询跨越的提交笔数分布）。
type DriftFinding struct {
	Cell             int     `json:"cell"`
	RatePerSec       float64 `json:"rate_per_sec"`
	Isolation        string  `json:"isolation"`
	Standard         string  `json:"standard"`
	RoundsWithDrift  int     `json:"rounds_with_drift"`
	TotalRounds      int     `json:"total_rounds"`
	MaxDeviation     int64   `json:"max_deviation_commits"`
	AvgDeviation     float64 `json:"avg_deviation_commits"`
	ExportDriftRounds int    `json:"export_internal_drift_rounds"`
	MaxExportDrift   int64   `json:"max_export_internal_drift"`
	Note             string  `json:"note"`
}

// MatrixResult 是四组实验的完整结果。
type MatrixResult struct {
	RanAt       time.Time      `json:"ran_at"`
	GoVersion   string         `json:"go_version"`
	Config      Config         `json:"config"`
	SeedOrders  int            `json:"seed_orders"`
	Rates       []float64      `json:"rates_per_sec"`
	Isolations  []Isolation    `json:"isolations"`
	Cells       []CellSummary  `json:"cells"`
	Episodes    []Episode      `json:"episodes"`
	Mismatches  []Mismatch     `json:"mismatches"`
	DriftFindings []DriftFinding `json:"drift_findings"`
	PinnedPass  bool           `json:"pinned_pass"`
	Pass        bool           `json:"pass"`
}

// MatrixRates 与 MatrixIsolations 是题目指定的示例取值。
var MatrixRates = []float64{2, 20}
var MatrixIsolations = []Isolation{ReadCommitted, RepeatableRead}

// RunMatrix 顺序执行四个分组：2/s-RC、2/s-RR、20/s-RC、20/s-RR。
func RunMatrix(cfg Config) *MatrixResult {
	if cfg.CellDuration == 0 {
		cfg = DefaultConfig()
	}
	res := &MatrixResult{
		RanAt: time.Now(), GoVersion: runtime.Version(), Config: cfg,
		SeedOrders: SeedOrders, Rates: append([]float64(nil), MatrixRates...),
		Isolations: append([]Isolation(nil), MatrixIsolations...),
		Episodes:   []Episode{}, Mismatches: []Mismatch{}, DriftFindings: []DriftFinding{},
	}
	cell := 0
	for _, rate := range MatrixRates {
		for _, iso := range MatrixIsolations {
			summary, episodes, mismatches, drift := runCell(cfg, cell, rate, iso)
			res.Cells = append(res.Cells, summary)
			res.Episodes = append(res.Episodes, episodes...)
			res.Mismatches = append(res.Mismatches, mismatches...)
			res.DriftFindings = append(res.DriftFindings, drift)
			cell++
		}
	}
	res.PinnedPass = true
	for _, c := range res.Cells {
		if c.PinnedBadRounds != 0 {
			res.PinnedPass = false
		}
	}
	// 通过标准：所有"差异笔数 vs 对账台账"核对偏差为 0，
	// 且规定的 RR 单事务集合在所有轮次都无散布。
	res.Pass = len(res.Mismatches) == 0 && res.PinnedPass
	return res
}

func runCell(cfg Config, cell int, rate float64, iso Isolation) (CellSummary, []Episode, []Mismatch, DriftFinding) {
	store := NewStore(SeedOrders)
	// 读写两侧使用各自独立的随机源（math/rand.Rand 非并发安全），种子固定可复现。
	readerRNG := rand.New(rand.NewSource(cfg.Seed + int64(cell)*7919 + int64(rate*100)))
	writerRNG := rand.New(rand.NewSource(cfg.Seed + 9973 + int64(cell)*104729))

	ctx, cancel := context.WithTimeout(context.Background(), cfg.CellDuration)
	defer cancel()

	var commits int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		interval := time.Duration(float64(time.Second) / rate) // 2/s -> 500ms；20/s -> 50ms
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				store.InsertAndCommit(int64(500 + writerRNG.Intn(4500)))
				atomic.AddInt64(&commits, 1)
			}
		}
	}()

	// 预热半个节拍，让写入流先进入稳态。
	select {
	case <-ctx.Done():
	case <-time.After(cfg.EpisodeGap / 2):
	}

	episodes := make([]Episode, 0, 16)
	pinnedRounds, pinnedBad := 0, 0
	idx := 0
	for ctx.Err() == nil {
		idx++
		ep := runEpisode(store, iso, rate, idx, readerRNG, cfg)
		ep.Cell = cell
		episodes = append(episodes, ep)

		// 修复姿势对照：同一时刻把整个对账集合放进一个 RR 只读事务。
		pinned := RunPinnedSet(store)
		pinnedRounds++
		ep.PinnedSpread = SnapshotSpread(pinned)
		ep.PinnedHeadlineDiff = HeadlineDiff(pinned)
		if ep.PinnedSpread != 0 || ep.PinnedHeadlineDiff != 0 {
			pinnedBad++
		}
		// 回填到已追加的切片元素。
		episodes[len(episodes)-1] = ep

		select {
		case <-ctx.Done():
		case <-time.After(cfg.EpisodeGap):
		}
	}
	cancel()
	wg.Wait()

	summary := summarizeCell(cell, rate, iso, cfg.CellDuration, atomic.LoadInt64(&commits),
		episodes, pinnedRounds, pinnedBad)

	mismatches := make([]Mismatch, 0)
	for _, e := range episodes {
		if !e.GapCheckMatch {
			mismatches = append(mismatches, Mismatch{
				Kind: "gap_vs_reconcile_record", Cell: cell, RatePerSec: rate,
				Isolation: string(iso), Episode: e.Index, ObservedDiff: e.ObservedDiff,
				ReconcileRecord: e.LedgerDelta, Deviation: e.Deviation,
			})
		}
	}
	drift := buildDriftFinding(cell, rate, iso, episodes)
	return summary, episodes, mismatches, drift
}

func runEpisode(s *Store, iso Isolation, rate float64, idx int, rng *rand.Rand, cfg Config) Episode {
	e := Episode{Index: idx, RatePerSec: rate, Isolation: string(iso)}

	// 1) 列表侧：事务外读。总数与分页是两条独立的自动提交语句。
	totalSnap := s.LatestSnapshot()
	e.ListTotalCSN = totalSnap.CSN
	e.ListTotal = s.Count(totalSnap)

	pageSnap := s.LatestSnapshot()
	page := s.Page(pageSnap, ListPage, PageSize)
	e.ListPageCSN = pageSnap.CSN
	e.ListPageRows = len(page)
	if len(page) > 0 {
		e.ListPageFirstID = page[0].ID
	}

	// 2) 人工间隔：用户从列表页切到后台导出，期间写入流持续提交。
	human := cfg.MinDelay + time.Duration(rng.Int63n(int64(cfg.MaxDelay-cfg.MinDelay)))
	time.Sleep(human)

	// 3) 导出侧：事务内读，隔离级别为本组变量。
	tx := s.Begin(iso)
	ec, ecSnap := tx.Count() // 导出总数（RR 下此句钉住快照；RC 下取最新快照）
	e.ExportTotal = ec
	e.ExportTotalCSN = ecSnap.CSN

	// COUNT 与明细 SELECT 之间存在真实的语句执行/取数间隔。
	step := cfg.ExportStepMin + time.Duration(rng.Int63n(int64(cfg.ExportStepMax-cfg.ExportStepMin)))
	time.Sleep(step)

	rows, erSnap := tx.AllIDs() // RR 复用钉住快照；RC 重新取最新快照
	e.ExportRows = len(rows)
	e.ExportRowsCSN = erSnap.CSN

	// 4) 对账核对：观测差异 vs 提交台账区间记录。
	e.ObservedDiff = ec - e.ListTotal
	e.LedgerDelta = s.CommitsBetween(e.ListTotalCSN, ecSnap.CSN)
	e.Deviation = e.ObservedDiff - e.LedgerDelta
	e.GapCheckMatch = e.Deviation == 0

	csns := []int64{e.ListTotalCSN, e.ListPageCSN, e.ExportTotalCSN, e.ExportRowsCSN}
	e.SetSpread = spreadOf(csns)
	e.ExportInternalDrift = s.CommitsBetween(ecSnap.CSN, erSnap.CSN)
	return e
}

func summarizeCell(cell int, rate float64, iso Isolation, dur time.Duration,
	commits int64, eps []Episode, pinnedRounds, pinnedBad int) CellSummary {
	sum := CellSummary{
		Cell: cell, RatePerSec: rate, Isolation: string(iso),
		DurationMS: dur.Milliseconds(), Episodes: len(eps),
		WriterCommits: commits, PinnedRounds: pinnedRounds, PinnedBadRounds: pinnedBad,
	}
	diffs := make([]int64, 0, len(eps))
	leds := make([]int64, 0, len(eps))
	var driftSum int64
	for _, e := range eps {
		diffs = append(diffs, e.ObservedDiff)
		leds = append(leds, e.LedgerDelta)
		sum.DiffSum += e.ObservedDiff
		sum.LedgerMax = max64(sum.LedgerMax, e.LedgerDelta)
		sum.MaxAbsDeviation = max64(sum.MaxAbsDeviation, abs64(e.Deviation))
		if !e.GapCheckMatch {
			sum.MismatchEpisodes++
		}
		if e.ExportInternalDrift > 0 {
			sum.ExportDriftRounds++
			sum.MaxExportDrift = max64(sum.MaxExportDrift, e.ExportInternalDrift)
		}
		if e.SetSpread > 0 {
			sum.SetDriftRounds++
			sum.MaxSetSpread = max64(sum.MaxSetSpread, e.SetSpread)
			driftSum += e.SetSpread
		}
	}
	sum.DiffMin, sum.DiffMax, sum.DiffMedian = stats(diffs)
	sum.LedgerMin, sum.LedgerMax, sum.LedgerMedian = stats(leds)
	_ = driftSum
	switch {
	case sum.MismatchEpisodes > 0:
		sum.Verdict = "差异笔数与对账记录存在偏差，需复查"
	case pinnedBad > 0:
		sum.Verdict = "台账核对一致，但 RR 统一集合对照出现散布"
	default:
		sum.Verdict = "差异笔数与对账台账逐轮一致（偏差 0）；RR 统一快照集合全部无散布"
	}
	return sum
}

func buildDriftFinding(cell int, rate float64, iso Isolation, eps []Episode) DriftFinding {
	f := DriftFinding{Cell: cell, RatePerSec: rate, Isolation: string(iso),
		Standard: "对账集合四查询必须同一快照（CSN 极差=0）", TotalRounds: len(eps)}
	var sum int64
	for _, e := range eps {
		if e.SetSpread > 0 {
			f.RoundsWithDrift++
			f.MaxDeviation = max64(f.MaxDeviation, e.SetSpread)
			sum += e.SetSpread
		}
		if e.ExportInternalDrift > 0 {
			f.ExportDriftRounds++
			f.MaxExportDrift = max64(f.MaxExportDrift, e.ExportInternalDrift)
		}
	}
	if len(eps) > 0 {
		f.AvgDeviation = float64(sum) / float64(len(eps))
	}
	switch {
	case iso == RepeatableRead && f.RoundsWithDrift > 0:
		f.Note = "旧拓扑中列表在事务外、导出在事务内，RR 只能保证导出内部一致；跨侧快照差仍在，需把列表查询也并入同一 RR 事务（见 pinned 对照）。"
	case iso == ReadCommitted:
		f.Note = "RC 下每条语句取新快照：集合跨提交时 CSN 极差即对不上的笔数；20/s 高并发下更易出现。修复=整集合一个 RR 只读事务。"
	default:
		f.Note = "旧拓扑跨侧快照差来自列表（事务外）与导出（事务内）的起点不同；规定姿势（整集合一个 RR 事务）下偏差为 0。"
	}
	return f
}

// stats 返回 min、max 与中位数。
func stats(xs []int64) (mn, mx int64, median float64) {
	if len(xs) == 0 {
		return 0, 0, 0
	}
	cp := append([]int64(nil), xs...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	mn, mx = cp[0], cp[len(cp)-1]
	n := len(cp)
	if n%2 == 1 {
		median = float64(cp[n/2])
	} else {
		median = float64(cp[n-1]+cp[n/2]) / 2
	}
	return
}

func spreadOf(csns []int64) int64 {
	if len(csns) == 0 {
		return 0
	}
	mn, mx := csns[0], csns[0]
	for _, c := range csns[1:] {
		if c < mn {
			mn = c
		}
		if c > mx {
			mx = c
		}
	}
	return mx - mn
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}
