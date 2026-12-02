package connlab

import (
	"fmt"
	"time"
)

// StudyConfig 是一次完整研究的参数（题目固定项 + 显式负载假设）。
type StudyConfig struct {
	PoolSize  int           // 池大小，题目取 20
	Watermark float64       // 告警水位（池占比），取 0.80
	Seed      int64         // 仿真随机种子
	Window    time.Duration // 监控窗口 30min
	Bucket    time.Duration // 曲线桶宽 10s
	Profile   []ProfileSegment
}

// DefaultStudyConfig 返回题目场景的默认参数。
func DefaultStudyConfig() StudyConfig {
	return StudyConfig{
		PoolSize:  20,
		Watermark: 0.80,
		Seed:      20261203,
		Window:    30 * time.Minute,
		Bucket:    10 * time.Second,
		Profile:   EveningProfile(),
	}
}

// GroupStat 是一个远程耗时组的对账结果。
type GroupStat struct {
	Group                  string  `json:"group"`
	Call                   string  `json:"call"`
	Zh                     string  `json:"zh"`
	DurationMS             int64   `json:"duration_ms"`
	ReadOnly               bool    `json:"read_only"`
	Compensable            bool    `json:"compensable"`
	InMoveSet              bool    `json:"in_move_set"`
	LittlePeakBusy         float64 `json:"little_peak_busy"`
	LittleRatioPct         float64 `json:"little_ratio_pct"`
	SimPlateauBusyAvg      float64 `json:"sim_plateau_busy_avg"`
	SimPeakBucketAvg       float64 `json:"sim_peak_bucket_avg"`
	SimPeakBucketMax       int     `json:"sim_peak_bucket_max"`
	SimInstantPeakBusy     int     `json:"sim_instant_peak_busy"`
	PeakQueueMax           int     `json:"peak_queue_max"`
	MaxQueueDrain          int     `json:"max_queue_drain"`
	WaitP95MS              float64 `json:"wait_p95_ms"`
	WaitP99MS              float64 `json:"wait_p99_ms"`
	WaitMaxMS              float64 `json:"wait_max_ms"`
	OverPool               bool    `json:"over_pool"`
	DevModelMonitorPct     float64 `json:"dev_model_monitor_pct"`
	RatioDevWatermarkPctPP float64 `json:"ratio_dev_watermark_pp"`
	Curve                  []Bucket
}

// Crossover 是一组的池满临界到达率。
type Crossover struct {
	Group        string  `json:"group"`
	Call         string  `json:"call"`
	DurationMS   int64   `json:"duration_ms"`
	CritRatePerS float64 `json:"crit_rate_per_s"`
	PeakRate     float64 `json:"peak_rate_per_s"`
	Crossed      bool    `json:"crossed"`
}

// ArchStat 是一种架构（远程调用相对事务边界的位置）的曲线对账。
type ArchStat struct {
	Mode               string  `json:"mode"`
	Title              string  `json:"title"`
	HoldMS             int64   `json:"hold_ms"`
	IncludesMoveSet    bool    `json:"includes_move_set_out"`
	LittlePeakBusy     float64 `json:"little_peak_busy"`
	LittleRatioPct     float64 `json:"little_ratio_pct"`
	SimPlateauBusyAvg  float64 `json:"sim_plateau_busy_avg"`
	SimPeakBucketAvg   float64 `json:"sim_peak_bucket_avg"`
	SimPeakBucketMax   int     `json:"sim_peak_bucket_max"`
	SimInstantPeakBusy int     `json:"sim_instant_peak_busy"`
	MaxQueueDrain      int     `json:"max_queue_drain"`
	WaitP99MS          float64 `json:"wait_p99_ms"`
	Served             int     `json:"served"`
	Curve              []Bucket
}

// Exception 是超标清单中的一行：必须写出耗时、调用与占比偏差。
type Exception struct {
	Group                      string  `json:"group"`
	Call                       string  `json:"call"`
	Zh                         string  `json:"zh"`
	DurationMS                 int64   `json:"duration_ms"`
	Reason                     string  `json:"reason"`
	NeedConnections            float64 `json:"need_connections"`
	PoolSize                   int     `json:"pool_size"`
	DemandPoolRatioPct         float64 `json:"demand_pool_ratio_pct"`
	RelativeOverPoolPct        float64 `json:"relative_over_pool_pct"`
	MonitorPlateauAvgRatioPct  float64 `json:"monitor_plateau_avg_ratio_pct"`
	MonitorPeakAvgRatioPct     float64 `json:"monitor_peak_avg_ratio_pct"`
	MonitorPeakMaxRatioPct     float64 `json:"monitor_peak_max_ratio_pct"`
	RatioDevVsWatermarkPP      float64 `json:"ratio_dev_vs_watermark_pp"`
	DemandDevVsWatermarkPP     float64 `json:"demand_dev_vs_watermark_pp"`
	ModelMonitorGapConnections float64 `json:"model_monitor_gap_connections"`
	PeakQueueMax               int     `json:"peak_queue_max"`
}

// ProofReport 汇总第 1、2 问的时间账证明。
type ProofReport struct {
	Canonical            *Timeline `json:"canonical"`
	MovedPreRemote       []Segment `json:"moved_pre_remote"`
	MovedConn            *Timeline `json:"moved_conn_timeline"`
	HoldIdentity         bool      `json:"hold_identity"`
	ExactRemoteSumMS     int64     `json:"exact_remote_sum_zero_local_ms"`
	RemoteSharePct       float64   `json:"remote_share_pct"`
	HoldReductionMS      int64     `json:"conn_hold_reduction_ms"`
	MovedRemoteOutsideMS int64     `json:"moved_remote_outside_conn_ms"`
}

// Study 是一次研究的全部产物（内存态，供 cmd 打印与测试断言）。
type Study struct {
	Config        StudyConfig        `json:"config"`
	Catalog       []Call             `json:"catalog"`
	MoveSet       []Call             `json:"move_set"`
	Proof         ProofReport        `json:"proof"`
	Groups        []GroupStat        `json:"groups"`
	Crossover     []Crossover        `json:"crossover"`
	Architectures []ArchStat         `json:"architectures"`
	Atomicity     []*AtomicityResult `json:"atomicity"`
	Exceptions    []Exception        `json:"exceptions"`
}

// RunStudy 执行全部证明与仿真，返回 Study。
func RunStudy(cfg StudyConfig) (*Study, error) {
	if cfg.PoolSize <= 0 {
		return nil, fmt.Errorf("connlab: PoolSize 必须 >= 1")
	}
	calls := Catalog()
	peak := PeakRate(cfg.Profile)
	wmConn := float64(cfg.PoolSize) * cfg.Watermark

	st := &Study{Config: cfg, Catalog: calls, MoveSet: MoveSet(calls)}

	// ---- 证明 1：持连时间恒等式（虚拟时钟，精确）----
	canon := RunTimeline(1, CanonicalSteps(calls), -1)
	if !canon.Identity() {
		return nil, fmt.Errorf("恒等式失败: hold=%v local=%v remote=%v", canon.Hold, canon.LocalTotal, canon.RemoteTotal)
	}
	// 零本地记账时，Hold 严格等于远程之和（题目原命题的精确形式）。
	zeroSteps := make([]Step, 0, len(calls))
	for _, c := range calls {
		cc := c
		zeroSteps = append(zeroSteps, Step{Kind: SegRemote, Name: c.Name, Group: c.Group, Call: &cc})
	}
	zeroTL := RunTimeline(2, zeroSteps, -1)
	if zeroTL.Hold != TotalRemote(calls) {
		return nil, fmt.Errorf("零本地口径下 hold=%v != remoteSum=%v", zeroTL.Hold, TotalRemote(calls))
	}
	preRemote, movedConn := RunMovedTimeline(calls)
	if !movedConn.Identity() {
		return nil, fmt.Errorf("移出后连接时间轴恒等式失败")
	}
	moveRemoteTotal := TotalRemote(st.MoveSet)
	st.Proof = ProofReport{
		Canonical:            canon,
		MovedPreRemote:       preRemote,
		MovedConn:            movedConn,
		HoldIdentity:         true,
		ExactRemoteSumMS:     zeroTL.RemoteMS(),
		RemoteSharePct:       canon.RemoteSharePct(),
		HoldReductionMS:      canon.HoldMS() - movedConn.HoldMS(),
		MovedRemoteOutsideMS: int64(moveRemoteTotal / time.Millisecond),
	}

	// ---- 四组远程耗时 -> 占用连接数 -> 监控曲线 ----
	for i, c := range calls {
		sim, err := Simulate(SimConfig{
			PoolSize: cfg.PoolSize, Hold: c.Duration, Profile: cfg.Profile,
			Window: cfg.Window, Bucket: cfg.Bucket, Seed: cfg.Seed, // 同一种子=同一到达过程，组间可比
		})
		if err != nil {
			return nil, err
		}
		little := LittleBusy(peak, c.Duration)
		plateau := sim.PeakPlateauBusyAvg
		gs := GroupStat{
			Group: c.Group, Call: c.Name, Zh: c.Zh, DurationMS: c.DurationMS(),
			ReadOnly: c.ReadOnly, Compensable: c.Compensable, InMoveSet: InMoveSet(c),
			LittlePeakBusy: round2(little), LittleRatioPct: round2(little / float64(cfg.PoolSize) * 100),
			SimPlateauBusyAvg:  round3(plateau),
			SimPeakBucketAvg:   round3(sim.PeakBucketBusyAvg),
			SimPeakBucketMax:   sim.PeakBucketBusyMax,
			SimInstantPeakBusy: sim.PeakBusy,
			PeakQueueMax:       sim.PeakQueueMax, MaxQueueDrain: sim.MaxQueue,
			WaitP95MS: round2(float64(sim.WaitP95 / time.Millisecond)),
			WaitP99MS: round2(float64(sim.WaitP99 / time.Millisecond)),
			WaitMaxMS: round2(float64(sim.WaitMax / time.Millisecond)),
			OverPool:  little > float64(cfg.PoolSize),
			Curve:     sim.Buckets,
		}
		if little > 0 {
			// 对账偏差用峰值平台桶均值（监控稳态读数）对 Little 预测。
			gs.DevModelMonitorPct = round2((plateau - little) / little * 100)
		}
		gs.RatioDevWatermarkPctPP = round2(plateau/float64(cfg.PoolSize)*100 - cfg.Watermark*100)
		st.Groups = append(st.Groups, gs)

		st.Crossover = append(st.Crossover, Crossover{
			Group: c.Group, Call: c.Name, DurationMS: c.DurationMS(),
			CritRatePerS: round2(CriticalRate(cfg.PoolSize, c.Duration)),
			PeakRate:     peak, Crossed: peak > CriticalRate(cfg.PoolSize, c.Duration),
		})

		if gs.OverPool {
			monPlateauRatio := plateau / float64(cfg.PoolSize) * 100
			monMaxRatio := float64(sim.PeakBucketBusyMax) / float64(cfg.PoolSize) * 100
			st.Exceptions = append(st.Exceptions, Exception{
				Group: c.Group, Call: c.Name, Zh: c.Zh, DurationMS: c.DurationMS(),
				Reason: fmt.Sprintf("峰值 λ=%.0f req/s 下 Little 需求 %.1f 连接 > 池容 %d（临界 λ_crit=%.1f）",
					peak, little, cfg.PoolSize, CriticalRate(cfg.PoolSize, c.Duration)),
				NeedConnections:            round2(little),
				PoolSize:                   cfg.PoolSize,
				DemandPoolRatioPct:         round2(little / float64(cfg.PoolSize) * 100),
				RelativeOverPoolPct:        round2((little - float64(cfg.PoolSize)) / float64(cfg.PoolSize) * 100),
				MonitorPlateauAvgRatioPct:  round2(monPlateauRatio),
				MonitorPeakAvgRatioPct:     round2(sim.PeakBucketBusyAvg / float64(cfg.PoolSize) * 100),
				MonitorPeakMaxRatioPct:     round2(monMaxRatio),
				RatioDevVsWatermarkPP:      round2(monMaxRatio - cfg.Watermark*100),
				DemandDevVsWatermarkPP:     round2(little/float64(cfg.PoolSize)*100 - cfg.Watermark*100),
				ModelMonitorGapConnections: round2(little - plateau),
				PeakQueueMax:               sim.PeakQueueMax,
			})
		}
		_ = i
	}

	// ---- 三种架构的全链路监控曲线 ----
	archHold := func(hold time.Duration, mode, title string, movedSetOut bool) (ArchStat, error) {
		sim, err := Simulate(SimConfig{
			PoolSize: cfg.PoolSize, Hold: hold, Profile: cfg.Profile,
			Window: cfg.Window, Bucket: cfg.Bucket, Seed: cfg.Seed,
		})
		if err != nil {
			return ArchStat{}, err
		}
		little := LittleBusy(peak, hold)
		return ArchStat{
			Mode: mode, Title: title, HoldMS: int64(hold / time.Millisecond),
			IncludesMoveSet:    movedSetOut,
			LittlePeakBusy:     round2(little),
			LittleRatioPct:     round2(little / float64(cfg.PoolSize) * 100),
			SimPlateauBusyAvg:  round3(sim.PeakPlateauBusyAvg),
			SimPeakBucketAvg:   round3(sim.PeakBucketBusyAvg),
			SimPeakBucketMax:   sim.PeakBucketBusyMax,
			SimInstantPeakBusy: sim.PeakBusy,
			MaxQueueDrain:      sim.MaxQueue,
			WaitP99MS:          round2(float64(sim.WaitP99 / time.Millisecond)),
			Served:             sim.Served,
			Curve:              sim.Buckets,
		}, nil
	}

	a1, err := archHold(canon.Hold, "in_tx_all", "现状: G1-G4 全部远程调用在事务内", false)
	if err != nil {
		return nil, err
	}
	a2, err := archHold(movedConn.Hold, "move_readonly_set", "第一批: 移出 M={G1,G2} 只读且可补偿调用", true)
	if err != nil {
		return nil, err
	}
	// 第二批 saga：M 之外再移出可补偿写 G3（带 coupon.release），G4 非可补偿留在事务。
	sagaHold := 12*time.Millisecond + Catalog()[3].Duration // local 12ms + G4(350ms)
	a3, err := archHold(sagaHold, "saga_compensable_writes", "第二批: 再移出可补偿写 G3(带补偿), G4 留短事务", true)
	if err != nil {
		return nil, err
	}
	st.Architectures = []ArchStat{a1, a2, a3}

	// ---- 证明 2：原子性缺口与补偿 ----
	st.Atomicity = AllAtomicityScenarios()

	// 水位连接数仅用于报告叙述。
	_ = wmConn
	return st, nil
}

func round2(v float64) float64 { return float64(int64(v*100+sign(v)*0.5)) / 100 }
func round3(v float64) float64 { return float64(int64(v*1000+sign(v)*0.5)) / 1000 }
func sign(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}
