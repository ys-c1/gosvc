package crossreport

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// Mode 是报表下发方式。
type Mode string

const (
	// ModeSerial 现状：应用内 for 循环逐库串行查询、内存拼接。
	ModeSerial Mode = "serial"
	// ModeParallel 改造一：goroutine 并行下发各库分支。
	ModeParallel Mode = "parallel"
	// ModeAgg 改造二：调用跨库聚合层，应用侧只发一次查询。
	ModeAgg Mode = "agg"
)

// Sleeper 抽象分支查询的耗时等待，便于测试用 Noop/缩放实现。
type Sleeper interface {
	Sleep(ctx context.Context, d time.Duration) error
}

// RealSleeper 按真实墙钟等待（证据实验室主运行使用）。
type RealSleeper struct{}

// Sleep 可被 ctx 取消的真实等待。
func (RealSleeper) Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NoopSleeper 不等待（账本/单元测试使用），连接与并发机制仍真实执行。
type NoopSleeper struct{}

// Sleep 立即返回。
func (NoopSleeper) Sleep(context.Context, time.Duration) error { return nil }

// ScaleSleeper 把耗时乘以 Scale（测试用，保留并发重叠但缩短墙钟）。
type ScaleSleeper struct {
	Scale float64
}

// Sleep 等待 d*Scale（下限 1ms，Scale<=0 时不等待）。
func (s ScaleSleeper) Sleep(ctx context.Context, d time.Duration) error {
	if s.Scale <= 0 {
		return nil
	}
	wait := time.Duration(float64(d) * s.Scale)
	if wait < time.Millisecond {
		wait = time.Millisecond
	}
	return RealSleeper{}.Sleep(ctx, wait)
}

// CellOpts 控制单个格子的执行口径。
type CellOpts struct {
	Experiment string // 事件日志里的实验标签
	DeadlineMS int    // >0 时作为 SLA/超时阈值写入结果
	Enforce    bool   // true 时用真实 context 截止时间取消在途分支
	ResetMeter bool   // true 时执行前清零连接峰值（顺序格子）
}

// CellResult 是一个 (K, 报表, 模式) 格子的完整对账结果。
type CellResult struct {
	Phase       string   `json:"phase"`
	Experiment  string   `json:"experiment,omitempty"`
	GroupK      int      `json:"group_k"`
	Group       string   `json:"group"`
	ReportID    string   `json:"report_id"`
	ReportName  string   `json:"report_name"`
	InAggSet    bool     `json:"in_agg_set"`
	Mode        Mode     `json:"mode"`
	BranchCount int      `json:"branch_count"`
	BranchRefs  []string `json:"branch_refs"`

	// 慢日志账本口径（整数 ms，逐条来自 BranchRecord.ElapsedMS）。
	LogSumMS int     `json:"log_sum_ms"`
	LogMaxMS int     `json:"log_max_ms"`
	BasisMS  float64 `json:"basis_ms"` // serial=sum；parallel/agg=max

	// 实测口径。
	StitchMS         float64 `json:"stitch_ms"`
	PredictedMS      float64 `json:"predicted_ms"` // basis + stitch(+agg 开销)
	MeasuredMS       float64 `json:"measured_ms"`  // 整个 handler 真实墙钟
	ReconcileDeltaMS float64 `json:"reconcile_delta_ms"`

	// 超时口径。
	DeadlineMS        int     `json:"deadline_ms"`
	TimedOut          bool    `json:"timed_out"`           // 账本响应是否越过 DeadlineMS
	DeadlineErr       bool    `json:"deadline_err"`        // 是否真实触发 ctx 取消
	OverrunMS         float64 `json:"overrun_ms"`          // basis - deadline（账本偏差）
	MeasuredOverrunMS float64 `json:"measured_overrun_ms"` // measured - deadline

	// 连接口径。
	PeakConnsTotal int64 `json:"peak_conns_total"` // 跨库池全局同时占用峰值
	AppAggPeak     int   `json:"app_agg_peak_conns,omitempty"`

	// 正确性。
	StitchChecksum    string `json:"stitch_checksum"`
	JoinedRows        int    `json:"joined_rows"`
	BranchesCompleted int    `json:"branches_completed"`
}

// Runner 执行三种下发模式；所有计时与连接仪表都走它。
type Runner struct {
	Sleeper Sleeper
	Pools   *PoolSet
	AggPool *Pool
	Ev      *EventLog
}

// NewRunner 建一个带全新库池与聚合层入口池的 Runner。
func NewRunner(s Sleeper, ev *EventLog, poolCap, aggCap int) *Runner {
	return &Runner{
		Sleeper: s,
		Pools:   NewPoolSet(poolCap, ev),
		AggPool: NewPool("agg-layer", aggCap, ev),
		Ev:      ev,
	}
}

// NewRunnerWithPools 用外部给定的池组（压力实验要自定义容量）建 Runner。
func NewRunnerWithPools(s Sleeper, ev *EventLog, ps *PoolSet, aggCap int) *Runner {
	return &Runner{Sleeper: s, Pools: ps, AggPool: NewPool("agg-layer", aggCap, ev), Ev: ev}
}

// execBranch 执行一路库查询：借连接 → 按慢日志耗时等待 → 还连接。
func (r *Runner) execBranch(ctx context.Context, rec BranchRecord, mode Mode, exp, rid string) error {
	conn, err := r.Pools.Pool(rec.DBID).Acquire(ctx, exp, string(mode), rid)
	if err != nil {
		return err
	}
	sleepErr := r.Sleeper.Sleep(ctx, time.Duration(rec.ElapsedMS)*time.Millisecond)
	conn.Release()
	return sleepErr
}

// RunCell 跑一个格子并产出对账结果。
func (r *Runner) RunCell(parent context.Context, recs []BranchRecord, rep Report, mode Mode, opts CellOpts) *CellResult {
	if opts.ResetMeter {
		r.Pools.ResetPeaks()
		r.AggPool.ResetPeak()
	}
	ctx := parent
	var cancel context.CancelFunc
	if opts.Enforce && opts.DeadlineMS > 0 {
		ctx, cancel = context.WithTimeout(parent, time.Duration(opts.DeadlineMS)*time.Millisecond)
		defer cancel()
	}

	sum, max := 0, 0
	refs := make([]string, 0, len(recs))
	for _, rec := range recs {
		sum += rec.ElapsedMS
		if rec.ElapsedMS > max {
			max = rec.ElapsedMS
		}
		refs = append(refs, rec.QueryID)
	}
	basis := float64(sum)
	if mode != ModeSerial {
		basis = float64(max)
	}

	res := &CellResult{
		Phase:       "matrix",
		Experiment:  opts.Experiment,
		GroupK:      recs[0].GroupK,
		Group:       GroupLabel(recs[0].GroupK),
		ReportID:    rep.ID,
		ReportName:  rep.Name,
		InAggSet:    rep.InAggSet(),
		Mode:        mode,
		BranchCount: len(recs),
		BranchRefs:  refs,
		LogSumMS:    sum,
		LogMaxMS:    max,
		BasisMS:     basis,
		DeadlineMS:  opts.DeadlineMS,
	}

	t0 := time.Now()
	var deadlineErr bool
	completed := int64(0)

	switch mode {
	case ModeSerial:
		for _, rec := range recs {
			if err := r.execBranch(ctx, rec, mode, opts.Experiment, rep.ID); err != nil {
				deadlineErr = true
				break
			}
			atomic.AddInt64(&completed, 1)
		}
		st := Stitch(recs)
		res.StitchMS = st.TotalMS
		res.StitchChecksum = st.Checksum
		res.JoinedRows = st.JoinedRows

	case ModeParallel:
		var wg sync.WaitGroup
		var errFlag atomic.Bool
		for _, rec := range recs {
			wg.Add(1)
			go func(rec BranchRecord) {
				defer wg.Done()
				if err := r.execBranch(ctx, rec, mode, opts.Experiment, rep.ID); err != nil {
					errFlag.Store(true)
					return
				}
				atomic.AddInt64(&completed, 1)
			}(rec)
		}
		wg.Wait()
		deadlineErr = errFlag.Load()
		st := Stitch(recs)
		res.StitchMS = st.TotalMS
		res.StitchChecksum = st.Checksum
		res.JoinedRows = st.JoinedRows

	case ModeAgg:
		// 应用侧只向聚合层借一条连接/发一次调用。
		ac, err := r.AggPool.Acquire(ctx, opts.Experiment, string(mode), rep.ID)
		if err != nil {
			deadlineErr = true
		} else {
			// 聚合层内部对 K 个库并行下发（连接占用发生在层内的池）。
			var wg sync.WaitGroup
			var errFlag atomic.Bool
			for _, rec := range recs {
				wg.Add(1)
				go func(rec BranchRecord) {
					defer wg.Done()
					if err := r.execBranch(ctx, rec, ModeParallel, opts.Experiment+":agg-inner", rep.ID); err != nil {
						errFlag.Store(true)
						return
					}
					atomic.AddInt64(&completed, 1)
				}(rec)
			}
			wg.Wait()
			deadlineErr = errFlag.Load()
			st := Stitch(recs)
			res.StitchMS = st.TotalMS
			res.StitchChecksum = st.Checksum
			res.JoinedRows = st.JoinedRows
			// 聚合层固定编排开销。
			if err := r.Sleeper.Sleep(ctx, time.Duration(AggOverheadMS)*time.Millisecond); err != nil {
				deadlineErr = true
			}
			ac.Release()
		}
		res.AppAggPeak = r.AggPool.PeakActive()
	}

	measured := float64(time.Since(t0).Nanoseconds()) / 1e6
	res.MeasuredMS = measured
	res.BranchesCompleted = int(atomic.LoadInt64(&completed))
	predicted := basis + res.StitchMS
	if mode == ModeAgg {
		predicted += AggOverheadMS
	}
	res.PredictedMS = predicted
	res.ReconcileDeltaMS = measured - predicted
	res.PeakConnsTotal = r.Pools.TotalPeak()
	res.DeadlineErr = deadlineErr
	if opts.DeadlineMS > 0 {
		res.TimedOut = basis > float64(opts.DeadlineMS)
		res.OverrunMS = math.Max(0, basis-float64(opts.DeadlineMS))
		res.MeasuredOverrunMS = math.Max(0, measured-float64(opts.DeadlineMS))
		if deadlineErr {
			res.TimedOut = true
		}
	}
	return res
}

// StressConfig 是连接占用压力实验配置。
type StressConfig struct {
	Name         string `json:"name"`
	K            int    `json:"k"`
	ReportID     string `json:"report_id"`
	Concurrency  int    `json:"concurrency"`
	PoolCapPerDB int    `json:"pool_cap_per_db"`
	DeadlineMS   int    `json:"deadline_ms"`
	Enforce      bool   `json:"enforce"`
	Mode         Mode   `json:"mode"`
	Description  string `json:"description"`
}

// StressResult 是一次并发压力实验的汇总。
type StressResult struct {
	Config          StressConfig   `json:"config"`
	WallMS          float64        `json:"wall_ms"`
	PeakTotalConns  int64          `json:"peak_total_conns"`
	PeakPerDB       map[string]int `json:"peak_per_db"`
	MaxQueueWaitMS  float64        `json:"max_queue_wait_ms"`
	AcquireTimeouts int            `json:"acquire_timeouts"`
	TimeoutRequests int            `json:"timeout_requests"`
	Cells           []CellResult   `json:"cells"`
}

// RunStress 以 C 个并发报表请求同时打同一个 (K, report) 格子，
// 使用独立容量的池组，量化连接峰值与排队/超时。
func (l *Lab) RunStress(cfg StressConfig) *StressResult {
	rep, ok := ReportByID(l.Reports, cfg.ReportID)
	if !ok {
		panic("unknown report " + cfg.ReportID)
	}
	recs := l.DS.RecordsForCell(cfg.K, cfg.ReportID)
	ps := NewPoolSet(cfg.PoolCapPerDB, l.Ev)
	rn := NewRunnerWithPools(l.sleeper(), l.Ev, ps, AggPoolCap)
	ps.ResetPeaks()

	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	cells := make([]CellResult, 0, cfg.Concurrency)
	for i := 0; i < cfg.Concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			c := rn.RunCell(context.Background(), recs, rep, cfg.Mode, CellOpts{
				Experiment: "stress:" + cfg.Name,
				DeadlineMS: cfg.DeadlineMS,
				Enforce:    cfg.Enforce,
				ResetMeter: false,
			})
			mu.Lock()
			cells = append(cells, *c)
			mu.Unlock()
		}()
	}
	t0 := time.Now()
	close(start)
	wg.Wait()
	wall := float64(time.Since(t0).Nanoseconds()) / 1e6

	maxWait := 0.0
	acqTO := 0
	for _, e := range l.Ev.All() {
		if e.Experiment != "stress:"+cfg.Name {
			continue
		}
		if e.Phase == "acquired" && e.WaitMS > maxWait {
			maxWait = e.WaitMS
		}
		if e.Phase == "acquire_timeout" {
			acqTO++
			if e.WaitMS > maxWait {
				maxWait = e.WaitMS
			}
		}
	}
	timeouts := 0
	for _, c := range cells {
		if c.DeadlineErr || c.TimedOut {
			timeouts++
		}
	}
	return &StressResult{
		Config:          cfg,
		WallMS:          wall,
		PeakTotalConns:  ps.TotalPeak(),
		PeakPerDB:       ps.PeakPerDB(),
		MaxQueueWaitMS:  maxWait,
		AcquireTimeouts: acqTO,
		TimeoutRequests: timeouts,
		Cells:           cells,
	}
}

// SweepRow 是并行度扫描中的一行实测。
type SweepRow struct {
	Setting     string  `json:"setting"` // gomaxprocs=1 / concurrency=4
	Kind        string  `json:"kind"`    // gomaxprocs|concurrency
	GroupK      int     `json:"group_k"`
	ReportID    string  `json:"report_id"`
	Mode        Mode    `json:"mode"`
	BasisMS     float64 `json:"basis_ms"`
	MeasuredMS  float64 `json:"measured_ms"`
	DeltaMS     float64 `json:"delta_ms"`
	RelDeltaPct float64 `json:"rel_delta_pct"`
	PeakConns   int64   `json:"peak_conns_total"`
	DeadlineErr bool    `json:"deadline_err"`
}

// Lab 持有数据集、目录与全局事件日志，是实验室的根对象。
type Lab struct {
	DS      *Dataset
	Reports []Report
	Ev      *EventLog
	// Sleeper 压力实验使用的等待实现；主运行用 RealSleeper，测试可注入缩放实现。
	Sleeper Sleeper
}

// NewLab 构建实验室（确定性数据，真实墙钟等待）。
func NewLab() *Lab {
	return &Lab{
		DS:      BuildDataset(),
		Reports: ReportCatalog(),
		Ev:      NewEventLog(),
		Sleeper: RealSleeper{},
	}
}

// sleeper 返回压力实验应使用的 Sleeper（缺省真实等待）。
func (l *Lab) sleeper() Sleeper {
	if l.Sleeper != nil {
		return l.Sleeper
	}
	return RealSleeper{}
}
