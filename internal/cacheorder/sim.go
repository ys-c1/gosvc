package cacheorder

import (
	"fmt"
	"math"
	"sort"
)

// Episode 是一次“缓存存在且未过期、但版本落后于库最新提交”的连续片段。
// 片段是地面真相台账的基本单位：一次持续不一致记一条，不管期间有多少次脏读。
type Episode struct {
	ID            int     `json:"id"`
	Cell          string  `json:"cell"`
	GroupCode     string  `json:"group_code"`
	GroupID       GroupID `json:"group_id"`
	Concurrency   int     `json:"concurrency"`
	Seed          int64   `json:"seed"`
	StartMS       int64   `json:"start_ms"`
	EndMS         int64   `json:"end_ms"`
	DurationMS    int64   `json:"duration_ms"`
	Cause         string  `json:"cause"`
	CacheVersion  int64   `json:"cache_version"`
	DBVersion     int64   `json:"db_version"`
	CaughtByRecon bool    `json:"caught_by_recon"`
	ReconRecordID int     `json:"recon_record_id"`
}

// ReconRecord 是对账器一次扫描发现并修复差异所写的对账记录。
type ReconRecord struct {
	ID           int     `json:"id"`
	Cell         string  `json:"cell"`
	GroupCode    string  `json:"group_code"`
	GroupID      GroupID `json:"group_id"`
	Concurrency  int     `json:"concurrency"`
	Seed         int64   `json:"seed"`
	TMS          int64   `json:"t_ms"`
	Key          string  `json:"key"`
	CacheVersion int64   `json:"cache_version"`
	DBVersion    int64   `json:"db_version"`
	Action       string  `json:"action"`
	EpisodeID    int     `json:"episode_id"`
}

// StaleRead 是一次客户端读到落后值的明细（仅保留样本，计数全量）。
type StaleRead struct {
	Cell        string `json:"cell"`
	GroupCode   string `json:"group_code"`
	Concurrency int    `json:"concurrency"`
	TMS         int64  `json:"t_ms"`
	ReaderID    int    `json:"reader_id"`
	Path        string `json:"path"` // cache_hit | db_snapshot
	ReturnedVer int64  `json:"returned_version"`
	DBVersion   int64  `json:"db_version"`
}

// CellSummary 是单个实验单元的汇总指标。
type CellSummary struct {
	Reads              int64   `json:"reads"`
	StaleReads         int64   `json:"stale_reads"`
	UpdatesScheduled   int     `json:"updates_scheduled"`
	AbortedUpdates     int     `json:"aborted_updates"`
	RetryExhausted     int     `json:"retry_exhausted"`
	WriterCacheFails   int     `json:"writer_cache_failures"` // 写协议自身的缓存变更失败次数（不含读回填）
	CacheOpFailures    int64   `json:"cache_op_failures"`     // 引擎口径：含读回填与全部重试尝试
	TrueEpisodes       int     `json:"true_episodes"`
	ReconRecords       int     `json:"recon_records"`
	CaughtEpisodes     int     `json:"caught_episodes"`
	MissedEpisodes     int     `json:"missed_episodes"`
	CoveragePct        float64 `json:"recon_coverage_pct"`
	CountDevPct        float64 `json:"count_dev_pct"` // (对账条数-真实片段数)/真实片段数
	TotalExposureMS    int64   `json:"total_exposure_ms"`
	MeanEpisodeMS      float64 `json:"mean_episode_ms"`
	MaxEpisodeMS       int64   `json:"max_episode_ms"`
	StaleReadRatePer1k float64 `json:"stale_reads_per_1k_reads"`
	EpisodePerUpdate   float64 `json:"episodes_per_update"`
}

// CellResult 是一个（组 × 并发 × 种子）单元的完整结果。
type CellResult struct {
	CellID       string        `json:"cell_id"`
	Group        GroupDef      `json:"group"`
	Config       Config        `json:"config"`
	Summary      CellSummary   `json:"summary"`
	Episodes     []Episode     `json:"episodes,omitempty"`
	Recon        []ReconRecord `json:"reconcile_records,omitempty"`
	StaleSamples []StaleRead   `json:"stale_read_samples,omitempty"`
	Stats        Stats         `json:"engine_stats"`
}

// Ledger 收集地面真相片段、对账记录与脏读样本。
type Ledger struct {
	cellID string
	g      GroupDef
	cfg    Config

	reads      int64
	staleReads int64
	samples    []StaleRead

	episodes []*Episode
	records  []*ReconRecord
	open     *Episode
	epSeq    int
	recSeq   int

	aborted        int
	retryExhausted int
	writerFails    int
}

func newLedger(cellID string, g GroupDef, cfg Config) *Ledger {
	return &Ledger{cellID: cellID, g: g, cfg: cfg}
}

// RecordRead 记录一次读响应并判定是否脏读（以响应时刻的库最新提交为准）。
func (l *Ledger) RecordRead(now int64, readerID int, path string, returnedVer, dbVer int64) {
	l.reads++
	if returnedVer != dbVer {
		l.staleReads++
		if l.cfg.StaleSampleCap > 0 && len(l.samples) < l.cfg.StaleSampleCap {
			l.samples = append(l.samples, StaleRead{
				Cell: l.cellID, GroupCode: l.g.Code, Concurrency: l.cfg.Concurrency,
				TMS: now, ReaderID: readerID, Path: path,
				ReturnedVer: returnedVer, DBVersion: dbVer,
			})
		}
	}
}

// Observe 在每个事件后检查不一致状态迁移，维护片段生命周期。
func (l *Ledger) Observe(now int64, e *Engine) {
	cv, dv, active := e.Divergence(Key)
	switch {
	case active && l.open == nil:
		l.epSeq++
		ep := &Episode{
			ID: l.epSeq, Cell: l.cellID, GroupCode: l.g.Code, GroupID: l.g.ID,
			Concurrency: l.cfg.Concurrency, Seed: l.cfg.Seed,
			StartMS: now, Cause: e.ConsumeHint(),
			CacheVersion: cv, DBVersion: dv,
		}
		if ep.Cause == "" {
			ep.Cause = "unattributed"
		}
		l.open = ep
		l.episodes = append(l.episodes, ep)
	case active && l.open != nil:
		// 片段持续中：刷新最新库版本，便于台账反映跨越的提交。
		l.open.DBVersion = dv
	case !active && l.open != nil:
		l.closeOpen(now)
	default:
		e.ConsumeHint() // 状态一致时丢弃成因提示
	}
}

func (l *Ledger) closeOpen(now int64) {
	ep := l.open
	ep.EndMS = now
	if ep.EndMS < ep.StartMS {
		ep.EndMS = ep.StartMS
	}
	ep.DurationMS = ep.EndMS - ep.StartMS
	l.open = nil
}

// CloseAt 在观测窗结束时强制收尾仍开放的片段。
func (l *Ledger) CloseAt(now int64) {
	if l.open != nil {
		l.closeOpen(now)
	}
}

// AddReconRecord 由对账器调用：为当前开放片段写一条对账记录并关联。
func (l *Ledger) AddReconRecord(now int64, cacheVer, dbVer int64, action string) *ReconRecord {
	l.recSeq++
	rec := &ReconRecord{
		ID: l.recSeq, Cell: l.cellID, GroupCode: l.g.Code, GroupID: l.g.ID,
		Concurrency: l.cfg.Concurrency, Seed: l.cfg.Seed,
		TMS: now, Key: Key, CacheVersion: cacheVer, DBVersion: dbVer, Action: action,
	}
	if l.open != nil {
		rec.EpisodeID = l.open.ID
		l.open.CaughtByRecon = true
		l.open.ReconRecordID = rec.ID
	}
	l.records = append(l.records, rec)
	return rec
}

// Result 汇总为 CellResult。
func (l *Ledger) Result(e *Engine) *CellResult {
	res := &CellResult{
		CellID: l.cellID, Group: l.g, Config: l.cfg,
		Stats: e.StatsSnapshot(),
	}
	s := CellSummary{
		Reads: l.reads, StaleReads: l.staleReads,
		UpdatesScheduled: l.cfg.UpdateCount,
		AbortedUpdates:   l.aborted, RetryExhausted: l.retryExhausted,
		WriterCacheFails: l.writerFails,
		CacheOpFailures:  e.stats.CacheOpFail,
		TrueEpisodes:     len(l.episodes), ReconRecords: len(l.records),
	}
	var exposure int64
	var maxDur int64
	for _, ep := range l.episodes {
		exposure += ep.DurationMS
		if ep.DurationMS > maxDur {
			maxDur = ep.DurationMS
		}
		if ep.CaughtByRecon {
			s.CaughtEpisodes++
		}
	}
	s.MissedEpisodes = s.TrueEpisodes - s.CaughtEpisodes
	s.TotalExposureMS = exposure
	s.MaxEpisodeMS = maxDur
	if s.TrueEpisodes > 0 {
		s.MeanEpisodeMS = float64(exposure) / float64(s.TrueEpisodes)
		s.CoveragePct = float64(s.CaughtEpisodes) / float64(s.TrueEpisodes) * 100
		s.CountDevPct = (float64(s.ReconRecords) - float64(s.TrueEpisodes)) / float64(s.TrueEpisodes) * 100
	}
	if l.reads > 0 {
		s.StaleReadRatePer1k = float64(l.staleReads) / float64(l.reads) * 1000
	}
	if l.cfg.UpdateCount > 0 {
		s.EpisodePerUpdate = float64(s.TrueEpisodes) / float64(l.cfg.UpdateCount)
	}
	res.Summary = s
	if l.cfg.IncludeLedger {
		res.Episodes = make([]Episode, 0, len(l.episodes))
		for _, ep := range l.episodes {
			res.Episodes = append(res.Episodes, *ep)
		}
		res.Recon = make([]ReconRecord, 0, len(l.records))
		for _, r := range l.records {
			res.Recon = append(res.Recon, *r)
		}
		res.StaleSamples = append([]StaleRead(nil), l.samples...)
	}
	return res
}

// RunCell 运行一个实验单元并返回结果。
func RunCell(g GroupDef, cfg Config) *CellResult {
	cellID := fmt.Sprintf("%s__C%d__seed%d", g.Code, cfg.Concurrency, cfg.Seed)
	e := NewEngine(cfg.Seed, cfg.CacheFailProb, cfg.Profile)
	if cfg.SerializeAll {
		e.EnableSerialization()
	}
	l := newLedger(cellID, g, cfg)
	e.observe = func(now int64) { l.Observe(now, e) }
	l.Observe(0, e) // 初始状态一致

	startReconciler(e, l, cfg)

	for i, t := range cfg.Schedule() {
		idx := i
		e.At(t, func() { runUpdate(e, l, g, cfg, idx) })
	}

	for r := 0; r < cfg.Concurrency; r++ {
		rid := r
		start := e.RNG().Int63n(cfg.StartJitter + 1)
		e.At(start, func() { runReaderLoop(e, l, cfg, rid) })
	}

	e.RunUntil(cfg.HorizonMS)
	l.CloseAt(cfg.HorizonMS)
	return l.Result(e)
}

// think 采样两次读请求之间的思考时间。
func think(cfg Config, e *Engine) int64 {
	if cfg.ThinkMax <= cfg.ThinkMin {
		return cfg.ThinkMin
	}
	return cfg.ThinkMin + e.RNG().Int63n(cfg.ThinkMax-cfg.ThinkMin+1)
}

// runReaderLoop 是一个缓存-Aside 读客户端的完整生命周期：
// 命中缓存直接返回；未命中读库快照并回填缓存；随后思考再循环。
// 串行化模式下整个读周期持有全局闸门（思考时间在闸外）。
func runReaderLoop(e *Engine, l *Ledger, cfg Config, readerID int) {
	if e.Now() >= cfg.HorizonMS {
		return
	}
	cycle := func() {
		e.CacheGet(Key, func(ent *Entry, hit bool) {
			now := e.Now()
			if hit {
				l.RecordRead(now, readerID, "cache_hit", ent.Version, e.db.Version)
				e.GateRelease()
				e.After(think(cfg, e), func() { runReaderLoop(e, l, cfg, readerID) })
				return
			}
			e.DBRead(Key, func(ver int64, val string) {
				now2 := e.Now()
				l.RecordRead(now2, readerID, "db_snapshot", ver, e.db.Version)
				// 读路径回填（τ1）：best-effort，失败则缓存保持缺失，下轮重试。
				e.CacheSet(Key, ver, val, cfg.TTLMS, func(ok bool) {
					_ = ok
					e.GateRelease()
					e.After(think(cfg, e), func() { runReaderLoop(e, l, cfg, readerID) })
				})
			})
		})
	}
	e.GateAcquire(cycle)
}

// runUpdate 按各组定义的顺序执行一次更新。newVer 从 1 开始（初始为 v0）。
func runUpdate(e *Engine, l *Ledger, g GroupDef, cfg Config, idx int) {
	newVer := int64(idx + 1)
	newVal := fmt.Sprintf("v%d", newVer)

	finish := func() { e.GateRelease() }

	switch g.ID {
	case G1DeleteThenDB:
		// 顺序：先删缓存；删除成功才写库；删除失败 fail-fast 中止（不写库）。
		e.GateAcquire(func() {
			e.CacheDel(Key, func(ok bool) {
				if !ok {
					l.aborted++
					l.writerFails++
					finish()
					return
				}
				e.DBWrite(Key, newVer, newVal, func() { finish() })
			})
		})

	case G2DBThenDeleteRetry:
		// 顺序：先写库提交，再删缓存；删除失败指数退避重试（τ3）。
		e.GateAcquire(func() {
			e.DBWrite(Key, newVer, newVal, func() {
				delWithRetry(e, l, cfg, 0, finish)
			})
		})

	case G3DBThenSet:
		// 顺序：先写库，再把新值 PUT 进缓存（τ2）；单次不重试。
		e.GateAcquire(func() {
			e.DBWrite(Key, newVer, newVal, func() {
				e.CacheSet(Key, newVer, newVal, cfg.TTLMS, func(ok bool) {
					if !ok {
						l.writerFails++ // G3 写后回填单次失败、无重试
					}
					finish()
				})
			})
		})

	case G4DBThenDeleteRecon:
		// 顺序：先写库，再删缓存（单次）；修复依赖周期对账（τ4，见 startReconciler）。
		e.GateAcquire(func() {
			e.DBWrite(Key, newVer, newVal, func() {
				e.CacheDel(Key, func(ok bool) {
					if !ok {
						l.writerFails++ // G4 单次删除失败，靠周期对账收口
					}
					finish()
				})
			})
		})
	}
}

// delWithRetry 执行带退避的缓存删除重试链；所有终止路径都释放闸门。
func delWithRetry(e *Engine, l *Ledger, cfg Config, attempt int, finish func()) {
	e.CacheDel(Key, func(ok bool) {
		if ok {
			finish()
			return
		}
		l.writerFails++
		if attempt+1 >= cfg.MaxDelAttempts {
			l.retryExhausted++
			finish()
			return
		}
		backoff := cfg.BackoffMS[0]
		if attempt < len(cfg.BackoffMS) {
			backoff = cfg.BackoffMS[attempt]
		}
		e.After(backoff, func() { delWithRetry(e, l, cfg, attempt+1, finish) })
	})
}

// startReconciler 启动周期对账器：每个扫描时刻比对版本，
// 发现当前开放不一致片段就写一条对账记录并按库回填修复。
// 它在所有组中都作为公共审计/兜底存在；对 G4 它就是定义中的 τ4 做法。
func startReconciler(e *Engine, l *Ledger, cfg Config) {
	var scan func()
	scan = func() {
		now := e.Now()
		if now > cfg.HorizonMS {
			return
		}
		// 先排下一次扫描（扫描节奏不受闸门排队影响）。
		e.After(cfg.ReconInterval, scan)
		// 对账本身也是一次“读比对 + 写修复”，串行化模式下同样必须持全局闸门。
		e.GateAcquire(func() {
			if l.open != nil {
				cv, dv, active := e.Divergence(Key)
				if active {
					l.AddReconRecord(now, cv, dv, "backfill_from_db")
					e.RepairBackfill(Key, cfg.TTLMS)
				}
			}
			e.GateRelease()
		})
	}
	e.At(cfg.ReconPhase, scan)
}

// SweepRow 是多种子复制中一个单元的聚合行（不保留台账）。
type SweepRow struct {
	Seed         int64   `json:"seed"`
	GroupCode    string  `json:"group_code"`
	GroupID      GroupID `json:"group_id"`
	Concurrency  int     `json:"concurrency"`
	Reads        int64   `json:"reads"`
	StaleReads   int64   `json:"stale_reads"`
	TrueEpisodes int     `json:"true_episodes"`
	ReconRecords int     `json:"recon_records"`
	Caught       int     `json:"caught"`
	ExposureMS   int64   `json:"exposure_ms"`
	MaxEpisodeMS int64   `json:"max_episode_ms"`
	CoveragePct  float64 `json:"coverage_pct"`
	CountDevPct  float64 `json:"count_dev_pct"`
}

// SweepStats 是某（组 × 并发）跨种子的描述统计。
type SweepStats struct {
	GroupCode    string  `json:"group_code"`
	Concurrency  int     `json:"concurrency"`
	N            int     `json:"n"`
	EpMean       float64 `json:"episodes_mean"`
	EpSD         float64 `json:"episodes_sd"`
	EpMin        int     `json:"episodes_min"`
	EpP50        int     `json:"episodes_p50"`
	EpP95        int     `json:"episodes_p95"`
	EpMax        int     `json:"episodes_max"`
	ReconMean    float64 `json:"recon_mean"`
	StaleMean    float64 `json:"stale_reads_mean"`
	ExposureMean float64 `json:"exposure_ms_mean"`
	CoverageMean float64 `json:"coverage_pct_mean"`
	DevMean      float64 `json:"count_dev_pct_mean"`
}

// ToSweepRow 从 CellResult 提取聚合行。
func (r *CellResult) ToSweepRow(seed int64) SweepRow {
	return SweepRow{
		Seed: seed, GroupCode: r.Group.Code, GroupID: r.Group.ID,
		Concurrency: r.Config.Concurrency, Reads: r.Summary.Reads,
		StaleReads: r.Summary.StaleReads, TrueEpisodes: r.Summary.TrueEpisodes,
		ReconRecords: r.Summary.ReconRecords, Caught: r.Summary.CaughtEpisodes,
		ExposureMS: r.Summary.TotalExposureMS, MaxEpisodeMS: r.Summary.MaxEpisodeMS,
		CoveragePct: r.Summary.CoveragePct, CountDevPct: r.Summary.CountDevPct,
	}
}

// SummarizeSweep 对一组同（组,并发）的行计算均值/标准差/分位数。
func SummarizeSweep(rows []SweepRow, code string, c int) SweepStats {
	ep := make([]int, 0, len(rows))
	st := make([]int64, 0, len(rows))
	rc := make([]int, 0, len(rows))
	ex := make([]int64, 0, len(rows))
	cov := make([]float64, 0, len(rows))
	dev := make([]float64, 0, len(rows))
	for _, r := range rows {
		if r.GroupCode != code || r.Concurrency != c {
			continue
		}
		ep = append(ep, r.TrueEpisodes)
		st = append(st, r.StaleReads)
		rc = append(rc, r.ReconRecords)
		ex = append(ex, r.ExposureMS)
		cov = append(cov, r.CoveragePct)
		dev = append(dev, r.CountDevPct)
	}
	sort.Ints(ep)
	out := SweepStats{GroupCode: code, Concurrency: c, N: len(ep)}
	out.EpMin = percentileInt(ep, 0)
	out.EpP50 = percentileInt(ep, 50)
	out.EpP95 = percentileInt(ep, 95)
	out.EpMax = percentileInt(ep, 100)
	out.EpMean = meanInt(ep)
	out.EpSD = sdInt(ep, out.EpMean)
	for _, v := range rc {
		out.ReconMean += float64(v)
	}
	if len(rc) > 0 {
		out.ReconMean /= float64(len(rc))
	}
	for _, v := range st {
		out.StaleMean += float64(v)
	}
	if len(st) > 0 {
		out.StaleMean /= float64(len(st))
	}
	for _, v := range ex {
		out.ExposureMean += float64(v)
	}
	if len(ex) > 0 {
		out.ExposureMean /= float64(len(ex))
	}
	for _, v := range cov {
		out.CoverageMean += v
	}
	if len(cov) > 0 {
		out.CoverageMean /= float64(len(cov))
	}
	for _, v := range dev {
		out.DevMean += v
	}
	if len(dev) > 0 {
		out.DevMean /= float64(len(dev))
	}
	return out
}

func percentileInt(sorted []int, p float64) int {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[len(sorted)-1]
	}
	idx := int(float64(len(sorted)-1) * p / 100)
	return sorted[idx]
}

func meanInt(xs []int) float64 {
	if len(xs) == 0 {
		return 0
	}
	var sum float64
	for _, x := range xs {
		sum += float64(x)
	}
	return sum / float64(len(xs))
}

func sdInt(xs []int, mean float64) float64 {
	if len(xs) < 2 {
		return 0
	}
	var ss float64
	for _, x := range xs {
		d := float64(x) - mean
		ss += d * d
	}
	return math.Sqrt(ss / float64(len(xs)-1))
}
