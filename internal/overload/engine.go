package overload

import (
	"fmt"
	"hash/fnv"
	"math"
	"math/rand"
	"sort"
)

// 结局原因（与监控状态码口径对应）。
const (
	OutcomeOK        = "ok"               // 200，DB 执行完成
	OutcomeTimeout   = "pool_timeout"     // 504，等连接超过 WaitTimeoutMS
	OutcomeDBFail    = "db_collapse_fail" // 500，DB 崩塌期快速失败
	OutcomeShed      = "degraded_shed"    // 503，降级阶梯整域摘除
	OutcomeRateLimit = "rate_limited"     // 429，域令牌桶拒绝
)

// SecSample 是监控系统按「秒 × 能力域」 scrape 到的一条聚合指标
// （artifacts/overload/monitoring.jsonl 的一行）。
type SecSample struct {
	ScenarioID  string  `json:"scenario"`
	CatalogKey  string  `json:"catalog"`
	Mode        string  `json:"mode"`
	Level       float64 `json:"level"`
	Sec         int     `json:"t_sec"`
	DomainID    string  `json:"domain"`
	Tier        string  `json:"tier"`
	Offered     int64   `json:"offered"`
	Admitted    int64   `json:"admitted"`
	OK          int64   `json:"ok"`
	Timeout     int64   `json:"err_pool_timeout"`
	DBFail      int64   `json:"err_db_collapse"`
	Shed        int64   `json:"shed_degraded"`
	RateLimited int64   `json:"rate_limited"`
	LatP50      float64 `json:"lat_p50_ms"`
	LatP95      float64 `json:"lat_p95_ms"`
	LatP99      float64 `json:"lat_p99_ms"`
	LatMax      float64 `json:"lat_max_ms"`
}

// DBSample 是共享下游 DB 池的秒级 gauge（db-monitoring.jsonl 一行）。
type DBSample struct {
	ScenarioID    string  `json:"scenario"`
	CatalogKey    string  `json:"catalog"`
	Mode          string  `json:"mode"`
	Level         float64 `json:"level"`
	Sec           int     `json:"t_sec"`
	ActiveMax     int     `json:"db_active_max"`
	QueuedMax     int     `json:"db_queued_max"`
	UtilAvg       float64 `json:"db_util_avg"`
	TimeoutRate   float64 `json:"db_timeout_rate_1s"`
	PoolEntries   int64   `json:"db_pool_entries_1s"`
	StateEnd      string  `json:"db_state_end"`
	CollapseCount int     `json:"collapse_count"`
}

// DBEvent 是共享下游状态翻转/阈值穿越的离散事件（db-events.jsonl 一行）。
type DBEvent struct {
	ScenarioID  string  `json:"scenario"`
	TMS         float64 `json:"t_ms"`
	Kind        string  `json:"kind"`
	QueueMax    int     `json:"queue_max,omitempty"`
	Active      int     `json:"active,omitempty"`
	TimeoutRate float64 `json:"timeout_rate,omitempty"`
	State       string  `json:"state,omitempty"`
	Detail      string  `json:"detail,omitempty"`
}

// DomainResult 是一个能力域在整个场景下的账本。
type DomainResult struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Route        string  `json:"route"`
	Tier         string  `json:"tier"`
	TierCN       string  `json:"tier_cn"`
	DegradeOrder int     `json:"degrade_order"`
	Rate0        float64 `json:"rate0_qps"`
	HoldMS       float64 `json:"db_hold_ms"`

	Offered     int64 `json:"offered"`
	Admitted    int64 `json:"admitted"`
	OK          int64 `json:"ok"`
	Timeout     int64 `json:"err_pool_timeout"`
	DBFail      int64 `json:"err_db_collapse"`
	Shed        int64 `json:"shed_degraded"`
	RateLimited int64 `json:"rate_limited"`

	Err5xx       int64   `json:"err_5xx"`
	ErrRate      float64 `json:"err_rate"`         // (timeout+dbfail)/offered
	UnavailRate  float64 `json:"unavailable_rate"` // (5xx+shed+rl)/offered
	Availability float64 `json:"availability"`     // 1 - unavail

	LatP50  float64 `json:"lat_p50_ms"`
	LatP95  float64 `json:"lat_p95_ms"`
	LatP99  float64 `json:"lat_p99_ms"`
	LatMax  float64 `json:"lat_max_ms"`
	WaitP95 float64 `json:"wait_p95_ms"`
}

// TierAgg 是分级聚合账。
type TierAgg struct {
	Tier         string  `json:"tier"`
	TierCN       string  `json:"tier_cn"`
	Domains      int     `json:"domain_count"`
	Offered      int64   `json:"offered"`
	Admitted     int64   `json:"admitted"`
	OK           int64   `json:"ok"`
	Err5xx       int64   `json:"err_5xx"`
	Timeout      int64   `json:"err_pool_timeout"`
	DBFail       int64   `json:"err_db_collapse"`
	Shed         int64   `json:"shed_degraded"`
	RateLimited  int64   `json:"rate_limited"`
	ErrRate      float64 `json:"err_rate"`
	UnavailRate  float64 `json:"unavailable_rate"`
	Availability float64 `json:"availability"`
	TrafficShare float64 `json:"traffic_share"` // 占场景总到达比例
	ErrorShare   float64 `json:"error_share"`   // 占场景 5xx 总数比例
}

// DBResult 是共享下游的崩溃时序证据。
type DBResult struct {
	PoolConns        int     `json:"pool_conns"`
	FirstSaturateMS  float64 `json:"first_saturate_ms"`      // 首次 active==C
	FirstQueueCritMS float64 `json:"first_queue_crit_ms"`    // 首次排队≥CollapseQueue
	FirstStormMS     float64 `json:"first_timeout_storm_ms"` // 首个 1s 超时率越限窗
	FirstCollapseMS  float64 `json:"first_collapse_ms"`      // 进入崩塌态
	CollapseCount    int     `json:"collapse_events"`
	RecoverCount     int     `json:"recover_events"`
	CollapsedSeconds int     `json:"collapsed_seconds"`
	PeakActive       int     `json:"peak_active"`
	PeakQueued       int     `json:"peak_queued"`
}

// Result 是一个场景的完整结果；流式监控明细用 json:"-" 不进 summary.json。
type Result struct {
	ScenarioID  string          `json:"scenario_id"`
	CatalogKey  string          `json:"catalog"`
	CatalogName string          `json:"catalog_name"`
	Mode        Mode            `json:"mode"`
	Level       float64         `json:"level"`
	DurationS   float64         `json:"duration_s"`
	Seed        int64           `json:"seed"`
	Domains     []*DomainResult `json:"domains"`
	Tiers       []*TierAgg      `json:"tiers"`
	DB          *DBResult       `json:"db"`
	FinalK      int             `json:"final_k"`
	ActiveSet   []string        `json:"active_set"`
	PlannedK    int             `json:"planned_k"`
	PlannedSet  []string        `json:"planned_set"`

	FirstAnyErrorMS  float64 `json:"first_any_error_ms"`  // 首个 5xx（超时/崩塌失败）时刻，-1=无
	FirstCoreErrorMS float64 `json:"first_core_error_ms"` // 首个核心域 5xx 时刻，-1=无

	SecSamples []SecSample   `json:"-"`
	DBSec      []DBSample    `json:"-"`
	Events     []DBEvent     `json:"-"`
	Ladder     []LadderTrace `json:"-"`
}

type request struct {
	seq     int64
	di      int
	tier    Tier
	arrive  float64
	enqueue float64
	end     float64 // 占用连接的预计完成时刻
}

type domainAcc struct {
	dr      *DomainResult
	rng     *rand.Rand
	lats    []float64
	waits   []float64
	secOff  int64
	secAdm  int64
	secOK   int64
	secTO   int64
	secDB   int64
	secShed int64
	secRL   int64
	secLats []float64
}

type sim struct {
	cfg     *Config
	cat     *Catalog
	mode    Mode
	level   float64
	sid     string
	seedKey string

	accs    []*domainAcc
	buckets []*TokenBucket
	ctrl    *LadderController

	conns   []*request // 长度 C；nil = 空闲
	free    []int
	activeN int

	qflat []*request
	qfh   int
	qpri  [3][]*request
	qph   [3]int

	collapsed     bool
	collapseUntil float64
	collapseCount int
	recoverCount  int
	collapsedSecs int
	firstSat      float64
	firstQCrit    float64
	firstStorm    float64
	firstCollapse float64
	firstAnyErr   float64
	firstCoreErr  float64
	qCurrent      int
	peakQ         int
	peakA         int

	secActiveMax int
	secQueueMax  int
	secActiveSum int64
	secTicks     int64
	secEntries   int64
	secTimeouts  int64

	curSec int

	secSamples []SecSample
	dbSamples  []DBSample
	events     []DBEvent
	seq        int64
	orderRng   *rand.Rand // 同 tick 到达处理顺序的公平洗牌（按 seedKey 固定，对照实验一致）
}

func seedKeyOf(c *Catalog) string {
	if c.SeedKey != "" {
		return c.SeedKey
	}
	return c.Key
}

// seedOrderHash 为「同 tick 到达洗牌」派生与目录绑定的稳定种子分量。
func seedOrderHash(key string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("order|" + key))
	return int64(h.Sum64() % 1_000_000_000)
}

// RunScenario 执行一个确定性场景并返回完整结果。
func RunScenario(sid string, cat *Catalog, mode Mode, level float64, cfg *Config) *Result {
	n := len(cat.Domains)
	s := &sim{
		cfg: cfg, cat: cat, mode: mode, level: level, sid: sid,
		seedKey:  seedKeyOf(cat),
		conns:    make([]*request, cfg.PoolConns),
		free:     make([]int, cfg.PoolConns),
		firstSat: -1, firstQCrit: -1, firstStorm: -1, firstCollapse: -1,
		firstAnyErr: -1, firstCoreErr: -1,
		orderRng: rand.New(rand.NewSource(cfg.Seed + 9091 + seedOrderHash(seedKeyOf(cat)))),
	}
	for i := range s.free {
		s.free[i] = i
	}
	s.accs = make([]*domainAcc, n)
	for i, d := range cat.Domains {
		s.accs[i] = &domainAcc{
			dr:  &DomainResult{ID: d.ID, Name: d.Name, Route: d.Route, Tier: d.Tier.String(), TierCN: d.Tier.CN(), DegradeOrder: d.DegradeOrder, Rate0: d.Rate0, HoldMS: d.HoldMS},
			rng: rand.New(rand.NewSource(seedFor(cfg.Seed, s.seedKey, d.ID))),
		}
	}
	if mode == ModeTiered {
		s.ctrl = NewLadderController(cfg, cat)
	}
	if mode == ModeTiered || mode == ModeQuota {
		mults := cfg.TierQuotaMult
		if mode == ModeQuota {
			mults = cfg.QuotaDemoMult
		}
		s.buckets = make([]*TokenBucket, n)
		for i, d := range cat.Domains {
			rate := d.Rate0 * mults[int(d.Tier)]
			burstS := cfg.BucketBurstS
			if mode == ModeQuota {
				burstS = 0.05 // 仅限流对照：小突发， shaping 立即生效
			}
			capacity := math.Max(1, rate*burstS)
			s.buckets[i] = NewTokenBucket(rate, capacity, 0)
		}
	}

	durMS := int(cfg.DurationS * 1000)
	totalMS := durMS + int(cfg.TailS*1000)
	ctrlEvery := int(cfg.ControlIntervalS * 1000)

	for tk := 0; tk < totalMS; tk++ {
		t := float64(tk)
		// 秒边界：先结清上一秒的监控样本与 DB 状态评估。
		if sec := tk / 1000; sec != s.curSec {
			s.flushSecond(s.curSec)
			s.flushDBSecond(s.curSec, t)
			s.resetSecondAcc()
			s.curSec = sec
		}

		// 1) 完成在途请求，释放连接。
		for ci, r := range s.conns {
			if r != nil && r.end <= t {
				s.completeOK(ci, r, t)
				s.conns[ci] = nil
				s.activeN--
				s.free = append(s.free, ci)
			}
		}

		// 2) 到达（只在正式时长内产生负载；tail 只排空）。
		if tk < durMS {
			// 先按各域固定种子生成本 tick 到达批次，再用独立洗牌随机化处理顺序：
			// 饱和池里「同一毫秒内先处理谁」不应由目录顺序决定，否则会人为制造
			// 沿降级序的错误率梯度。洗牌流只绑定目录种子键，标签交换对照完全一致。
			batch := make([]int, 0, 16)
			for i, d := range cat.Domains {
				mean := d.Rate0 * level * cfg.TickMS / 1000
				cnt := poisson(s.accs[i].rng, mean)
				for k := 0; k < cnt; k++ {
					batch = append(batch, i)
				}
			}
			for i := len(batch) - 1; i > 0; i-- {
				j := s.orderRng.Intn(i + 1)
				batch[i], batch[j] = batch[j], batch[i]
			}
			for _, di := range batch {
				s.arrive(di, t)
			}
			if s.ctrl != nil && tk > 0 && tk%ctrlEvery == 0 {
				s.ctrl.Control(t)
			}
		}

		// 3) 等待超时淘汰（队列按入队时间 FIFO，过期者必在队首）。
		if mode == ModeFlat || mode == ModeSwap {
			s.expireFlat(t)
		} else {
			for tier := 0; tier < 3; tier++ {
				s.expirePri(tier, t)
			}
		}

		// 4) 把排队请求泵到空闲连接（分级模式严格按 tier 优先级）。
		for len(s.free) > 0 {
			di, r := s.popNextWaiter()
			if r == nil {
				break
			}
			ci := s.free[len(s.free)-1]
			s.free = s.free[:len(s.free)-1]
			s.startRequest(ci, r, t)
			_ = di
		}

		// 5) DB  gauge。
		qlen := s.queueLenFlat()
		if mode != ModeFlat && mode != ModeSwap {
			for tier := 0; tier < 3; tier++ {
				qlen += s.queueLenPri(tier)
			}
		}
		s.qCurrent = qlen
		if s.activeN > s.peakA {
			s.peakA = s.activeN
		}
		if qlen > s.peakQ {
			s.peakQ = qlen
		}
		if s.activeN >= cfg.PoolConns && s.firstSat < 0 {
			s.firstSat = t
			s.addEvent(DBEvent{TMS: t, Kind: "first_saturation", Active: s.activeN, Detail: "共享连接池 C 条连接全部占用"})
		}
		if qlen >= cfg.CollapseQueue && s.firstQCrit < 0 {
			s.firstQCrit = t
			s.addEvent(DBEvent{TMS: t, Kind: "queue_critical", QueueMax: qlen, Active: s.activeN, Detail: "排队长度达到崩塌阈值"})
		}
		if s.activeN > s.secActiveMax {
			s.secActiveMax = s.activeN
		}
		if qlen > s.secQueueMax {
			s.secQueueMax = qlen
		}
		s.secActiveSum += int64(s.activeN)
		s.secTicks++
	}
	s.flushSecond(s.curSec)
	s.flushDBSecond(s.curSec, float64(totalMS))

	return s.buildResult(sid, cat, mode, level, cfg)
}

func poisson(r *rand.Rand, mean float64) int {
	if mean <= 0 {
		return 0
	}
	l := math.Exp(-mean)
	p := 1.0
	k := 0
	for p > l {
		k++
		p *= r.Float64()
	}
	return k - 1
}

func (s *sim) addEvent(e DBEvent) {
	e.ScenarioID = s.sid
	s.events = append(s.events, e)
}

func (s *sim) arrive(di int, t float64) {
	d := s.cat.Domains[di]
	a := s.accs[di]
	a.dr.Offered++
	a.secOff++
	if s.ctrl != nil {
		s.ctrl.CountArrival(di)
	}
	s.seq++
	r := &request{seq: s.seq, di: di, tier: d.Tier, arrive: t, enqueue: t}

	// 准入层：降级阶梯闸门。
	if s.mode == ModeTiered && s.ctrl != nil && d.DegradeOrder < s.ctrl.K() {
		a.dr.Shed++
		a.secShed++
		return
	}
	// 准入层：域令牌桶（tiered 与 quota 模式生效）。
	if s.buckets != nil && !s.buckets[di].Allow(t) {
		a.dr.RateLimited++
		a.secRL++
		return
	}

	a.dr.Admitted++
	a.secAdm++
	s.secEntries++

	// 立即尝试占用空闲连接。
	if len(s.free) > 0 {
		ci := s.free[len(s.free)-1]
		s.free = s.free[:len(s.free)-1]
		s.startRequest(ci, r, t)
		return
	}
	// 否则进入对应队列。
	if s.mode == ModeFlat || s.mode == ModeSwap {
		s.qflat = append(s.qflat, r)
	} else {
		s.qpri[int(d.Tier)] = append(s.qpri[int(d.Tier)], r)
	}
}

// startRequest 让请求在连接 ci 上开始执行；崩塌期可能快速失败。
func (s *sim) startRequest(ci int, r *request, t float64) {
	a := s.accs[r.di]
	wait := t - r.enqueue
	a.waits = append(a.waits, wait)

	if s.collapsed && a.rng.Float64() < s.cfg.CollapseFailProb {
		// DB 崩塌：获取连接即被下游拒绝（连接数/线程打满后的 fast-fail）。
		a.dr.DBFail++
		a.secDB++
		a.lats = append(a.lats, t-r.arrive)
		a.secLats = append(a.secLats, t-r.arrive)
		s.noteFirstError(r, t)
		s.free = append(s.free, ci) // 连接并未真正占用
		return
	}
	jitter := 1 + s.cfg.HoldJitter*(2*a.rng.Float64()-1)
	mult := 1.0
	if s.collapsed {
		mult = s.cfg.CollapseHoldMult // 争用/锁/缓冲膨胀导致服务时间放大
	}
	hold := s.cat.Domains[r.di].HoldMS * jitter * mult
	r.end = t + math.Max(1, hold)
	s.conns[ci] = r
	s.activeN++
}

// noteFirstError 记录首个 5xx 与首个核心域 5xx 的仿真时刻（崩塌顺序证据）。
func (s *sim) noteFirstError(r *request, t float64) {
	if s.firstAnyErr < 0 {
		s.firstAnyErr = t
	}
	if r.tier == TierCore && s.firstCoreErr < 0 {
		s.firstCoreErr = t
	}
}

func (s *sim) completeOK(ci int, r *request, t float64) {
	a := s.accs[r.di]
	a.dr.OK++
	a.secOK++
	lat := t - r.arrive
	a.lats = append(a.lats, lat)
	a.secLats = append(a.secLats, lat)
}

func (s *sim) expireFlat(t float64) {
	q := s.qflat
	for s.qfh < len(q) {
		r := q[s.qfh]
		if t-r.arrive <= s.cfg.WaitTimeoutMS {
			break // 队首未超时，后面更晚入队的也不会超时
		}
		s.qfh++
		s.recordTimeout(r, t)
	}
	s.compactFlat()
}

func (s *sim) expirePri(tier int, t float64) {
	q := s.qpri[tier]
	h := s.qph[tier]
	for h < len(q) {
		r := q[h]
		if t-r.arrive <= s.cfg.WaitTimeoutMS {
			break
		}
		h++
		s.recordTimeout(r, t)
	}
	s.qph[tier] = h
	s.compactPri(tier)
}

func (s *sim) recordTimeout(r *request, t float64) {
	a := s.accs[r.di]
	a.dr.Timeout++
	a.secTO++
	s.secTimeouts++
	s.noteFirstError(r, t)
	a.lats = append(a.lats, t-r.arrive)
	a.secLats = append(a.secLats, t-r.arrive)
}

func (s *sim) compactFlat() {
	if s.qfh > 4096 && s.qfh*2 > len(s.qflat) {
		s.qflat = append([]*request(nil), s.qflat[s.qfh:]...)
		s.qfh = 0
	}
}

func (s *sim) compactPri(tier int) {
	q := s.qpri[tier]
	h := s.qph[tier]
	if h > 4096 && h*2 > len(q) {
		s.qpri[tier] = append([]*request(nil), q[h:]...)
		s.qph[tier] = 0
	}
}

func (s *sim) queueLenFlat() int { return len(s.qflat) - s.qfh }

func (s *sim) queueLenPri(tier int) int { return len(s.qpri[tier]) - s.qph[tier] }

// popNextWaiter 按调度规则取下一个等待请求；返回域下标（当前未用）与请求。
func (s *sim) popNextWaiter() (int, *request) {
	if s.mode == ModeFlat || s.mode == ModeSwap {
		if s.queueLenFlat() == 0 {
			return -1, nil
		}
		r := s.qflat[s.qfh]
		s.qfh++
		s.compactFlat()
		return r.di, r
	}
	for tier := 0; tier < 3; tier++ {
		if s.queueLenPri(tier) > 0 {
			r := s.qpri[tier][s.qph[tier]]
			s.qph[tier]++
			s.compactPri(tier)
			return r.di, r
		}
	}
	return -1, nil
}

func (s *sim) resetSecondAcc() {
	for _, a := range s.accs {
		a.secOff, a.secAdm, a.secOK, a.secTO, a.secDB, a.secShed, a.secRL = 0, 0, 0, 0, 0, 0, 0
		a.secLats = nil
	}
	s.secActiveMax, s.secQueueMax = 0, 0
	s.secActiveSum, s.secTicks = 0, 0
	s.secEntries, s.secTimeouts = 0, 0
}

func (s *sim) flushSecond(sec int) {
	for i, a := range s.accs {
		d := s.cat.Domains[i]
		smp := SecSample{
			ScenarioID: s.sid, CatalogKey: s.cat.Key, Mode: string(s.mode), Level: s.level,
			Sec: sec, DomainID: d.ID, Tier: d.Tier.String(),
			Offered: a.secOff, Admitted: a.secAdm, OK: a.secOK,
			Timeout: a.secTO, DBFail: a.secDB, Shed: a.secShed, RateLimited: a.secRL,
		}
		if len(a.secLats) > 0 {
			qs := quantiles(a.secLats)
			smp.LatP50, smp.LatP95, smp.LatP99, smp.LatMax = qs[0], qs[1], qs[2], qs[3]
		}
		s.secSamples = append(s.secSamples, smp)
	}
}

// flushDBSecond 结清秒级 DB gauge，并执行崩塌/恢复状态机。boundaryMS 是该秒结束的仿真时刻。
func (s *sim) flushDBSecond(sec int, boundaryMS float64) {
	rate := 0.0
	if s.secEntries > 0 {
		rate = float64(s.secTimeouts) / float64(s.secEntries)
	}
	util := 0.0
	if s.secTicks > 0 {
		util = float64(s.secActiveSum) / float64(s.secTicks) / float64(s.cfg.PoolConns)
	}
	qmax := s.secQueueMax
	qNow := s.qCurrent // 秒末（边界时刻）仍在排队的长度，比秒内峰值更能代表持续压力

	if !s.collapsed {
		storm := s.secEntries >= 20 && rate >= s.cfg.CollapseTimeoutRate
		queueCritNow := qNow >= s.cfg.CollapseQueue
		if storm || queueCritNow {
			s.collapsed = true
			s.collapseCount++
			now := boundaryMS
			s.collapseUntil = now + s.cfg.CollapseCooldownS*1000
			if s.firstCollapse < 0 {
				s.firstCollapse = now
			}
			if storm && s.firstStorm < 0 {
				s.firstStorm = now
			}
			s.addEvent(DBEvent{TMS: now, Kind: "collapse_start", QueueMax: qmax, TimeoutRate: rate, State: "collapsed",
				Detail: fmt.Sprintf("共享 DB 池打穿：秒末排队=%d（秒峰=%d），1s 超时率=%.2f；进入崩塌态", qNow, qmax, rate)})
		} else if (storm || qmax >= s.cfg.CollapseQueue) && s.firstStorm < 0 {
			s.firstStorm = boundaryMS
			s.addEvent(DBEvent{TMS: boundaryMS, Kind: "timeout_storm", QueueMax: qmax, TimeoutRate: rate,
				Detail: fmt.Sprintf("1s 窗口压力越限但未维持（秒末排队=%d）", qNow)})
		}
	} else {
		s.collapsedSecs++
		now := boundaryMS
		if now >= s.collapseUntil {
			recover := qNow < int(s.cfg.RecoverQueue) && rate < s.cfg.RecoverTimeoutRate
			if recover {
				s.collapsed = false
				s.recoverCount++
				s.addEvent(DBEvent{TMS: now, Kind: "collapse_recover", QueueMax: qmax, TimeoutRate: rate, State: "healthy",
					Detail: fmt.Sprintf("排队与超时率回落到恢复阈值以下（秒末排队=%d）", qNow)})
			} else {
				s.collapseUntil = now + 1000
			}
		}
	}

	s.dbSamples = append(s.dbSamples, DBSample{
		ScenarioID: s.sid, CatalogKey: s.cat.Key, Mode: string(s.mode), Level: s.level,
		Sec: sec, ActiveMax: s.secActiveMax, QueuedMax: qmax, UtilAvg: util,
		TimeoutRate: rate, PoolEntries: s.secEntries,
		StateEnd:      map[bool]string{true: "collapsed", false: "healthy"}[s.collapsed],
		CollapseCount: s.collapseCount,
	})
}

func quantiles(xs []float64) [4]float64 {
	cp := append([]float64(nil), xs...)
	sort.Float64s(cp)
	n := len(cp)
	q := func(p float64) float64 {
		idx := int(math.Ceil(p*float64(n))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= n {
			idx = n - 1
		}
		return cp[idx]
	}
	return [4]float64{q(0.50), q(0.95), q(0.99), cp[n-1]}
}

func (s *sim) buildResult(sid string, cat *Catalog, mode Mode, level float64, cfg *Config) *Result {
	r := &Result{
		ScenarioID: sid, CatalogKey: cat.Key, CatalogName: cat.Name, Mode: mode, Level: level,
		DurationS: cfg.DurationS, Seed: cfg.Seed,
		PlannedK:         PlannedK(cat, level, cfg.BudgetB()),
		PlannedSet:       PlannedSet(cat, level, cfg.BudgetB()),
		FirstAnyErrorMS:  s.firstAnyErr,
		FirstCoreErrorMS: s.firstCoreErr,
		SecSamples:       s.secSamples, DBSec: s.dbSamples, Events: s.events,
	}
	for i, a := range s.accs {
		d := cat.Domains[i]
		dr := a.dr
		dr.Err5xx = dr.Timeout + dr.DBFail
		if dr.Offered > 0 {
			dr.ErrRate = float64(dr.Err5xx) / float64(dr.Offered)
			dr.UnavailRate = float64(dr.Err5xx+dr.Shed+dr.RateLimited) / float64(dr.Offered)
			dr.Availability = 1 - dr.UnavailRate
		}
		if len(a.lats) > 0 {
			qs := quantiles(a.lats)
			dr.LatP50, dr.LatP95, dr.LatP99, dr.LatMax = qs[0], qs[1], qs[2], qs[3]
		}
		if len(a.waits) > 0 {
			wc := append([]float64(nil), a.waits...)
			sort.Float64s(wc)
			dr.WaitP95 = wc[int(math.Ceil(0.95*float64(len(wc)))-1)]
		}
		_ = d
		r.Domains = append(r.Domains, dr)
	}

	// tier 聚合
	tierOrder := []Tier{TierCore, TierImportant, TierNonCore}
	var totalErr int64
	for _, dr := range r.Domains {
		totalErr += dr.Err5xx
	}
	for _, t := range tierOrder {
		ag := &TierAgg{Tier: t.String(), TierCN: t.CN()}
		for i, d := range cat.Domains {
			dr := r.Domains[i]
			if d.Tier != t {
				continue
			}
			ag.Domains++
			ag.Offered += dr.Offered
			ag.Admitted += dr.Admitted
			ag.OK += dr.OK
			ag.Err5xx += dr.Err5xx
			ag.Timeout += dr.Timeout
			ag.DBFail += dr.DBFail
			ag.Shed += dr.Shed
			ag.RateLimited += dr.RateLimited
		}
		if ag.Offered > 0 {
			ag.ErrRate = float64(ag.Err5xx) / float64(ag.Offered)
			ag.UnavailRate = float64(ag.Err5xx+ag.Shed+ag.RateLimited) / float64(ag.Offered)
			ag.Availability = 1 - ag.UnavailRate
		}
		r.Tiers = append(r.Tiers, ag)
	}
	totalOffered := int64(0)
	for _, ag := range r.Tiers {
		totalOffered += ag.Offered
	}
	for _, ag := range r.Tiers {
		if totalOffered > 0 {
			ag.TrafficShare = float64(ag.Offered) / float64(totalOffered)
		}
		if totalErr > 0 {
			ag.ErrorShare = float64(ag.Err5xx) / float64(totalErr)
		}
	}

	r.DB = &DBResult{
		PoolConns:        cfg.PoolConns,
		FirstSaturateMS:  s.firstSat,
		FirstQueueCritMS: s.firstQCrit,
		FirstStormMS:     s.firstStorm,
		FirstCollapseMS:  s.firstCollapse,
		CollapseCount:    s.collapseCount,
		RecoverCount:     s.recoverCount,
		CollapsedSeconds: s.collapsedSecs,
		PeakActive:       s.peakA,
		PeakQueued:       s.peakQ,
	}
	if s.ctrl != nil {
		r.FinalK = s.ctrl.K()
		r.ActiveSet = s.ctrl.ActiveSet()
		r.Ladder = s.ctrl.Trace
		for i := range r.Ladder {
			r.Ladder[i].ScenarioID = sid
		}
	} else {
		r.FinalK = 0
		r.ActiveSet = nil
	}
	return r
}
