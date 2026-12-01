// Package budgetbench 是预算传播问题的实测台：
// 用真实时钟、真实 goroutine 与计时器跑三层串行链，对四组分配方案
// 分别在"朴素独立超时"与"剩余预算传播"两种纪律下压测，
// 输出 records.json / stress-samples.csv / worst-case.csv / table.md。
//
// 场景脚本由固定种子生成一次，所有方案/模式回放同一份脚本，保证可比。
package budgetbench

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"gosvc/internal/budget"
)

// LayerCount 题设层数。
const LayerCount = 3

// Profile 描述某一层正常负载的服务时长分布（毫秒）。
type Profile struct {
	Name   string  `json:"name"`
	MeanMS float64 `json:"mean_ms"`
	StdMS  float64 `json:"std_ms"`
	MinMS  float64 `json:"min_ms"`
	MaxMS  float64 `json:"max_ms"`
}

// DefaultProfiles 对应三层 mock 中间件的正常工作量：
// 鉴权 / 限流配额 / 下游调用（逐层变重）。
func DefaultProfiles() []Profile {
	return []Profile{
		{Name: "auth", MeanMS: 12, StdMS: 4, MinMS: 2, MaxMS: 40},
		{Name: "ratelimit", MeanMS: 8, StdMS: 3, MinMS: 1, MaxMS: 25},
		{Name: "downstream", MeanMS: 120, StdMS: 28, MinMS: 20, MaxMS: 300},
	}
}

// DefaultSchemes 是四组分配方案（单位毫秒）。
//
//	S1 [800,800,800] 每层按接口上限满配 —— 朴素读法的真实翻车形态；
//	S2 [300,300,300] 看似公平的均分，合计 900 已超 800；
//	S3 [250,250,250] 区间内均分，合计 750（留 50ms 给开销/调度）；
//	S4 [150,200,400] 按层成本加权，合计 750，落在可行区间内。
func DefaultSchemes() []budget.Scheme {
	ms := func(n int64) time.Duration { return time.Duration(n) * time.Millisecond }
	return []budget.Scheme{
		{Name: "S1-full-800-each", Note: "每层独立超时=800（把接口上限误当每层上限）", Shares: []time.Duration{ms(800), ms(800), ms(800)}},
		{Name: "S2-equal-300", Note: "三层均分 300，Σ=900 超过接口上限 800", Shares: []time.Duration{ms(300), ms(300), ms(300)}},
		{Name: "S3-equal-250", Note: "可行区间内均分 250，Σ=750", Shares: []time.Duration{ms(250), ms(250), ms(250)}},
		{Name: "S4-weighted", Note: "按层成本加权 [150,200,400]，Σ=750", Shares: []time.Duration{ms(150), ms(200), ms(400)}},
	}
}

// DefaultFloors 是各层的计划下限 l_i（毫秒），依据校准压测的正常队列 p99 取整留余量。
func DefaultFloors() []time.Duration {
	ms := func(n int64) time.Duration { return time.Duration(n) * time.Millisecond }
	return []time.Duration{ms(50), ms(50), ms(200)}
}

// Config 控制一次实测的规模与负载。所有时长阈值用毫秒浮点表达，便于 JSON。
type Config struct {
	CapMS        float64 `json:"cap_ms"`        // 接口耗时上限 B=800
	GuardMS      float64 `json:"guard_ms"`      // 传播截止预留的计时/调度余量 g=10（实测骨架 max<1ms）
	ReserveMS    float64 `json:"reserve_ms"`    // 分配时扣除的开销预留 δ=25
	FloorsMS     []int64 `json:"floors_ms"`     // 各层下限
	Requests     int     `json:"requests"`      // 每方案每模式压测请求数
	Workers      int     `json:"workers"`       // 并发 worker
	Seed         int64   `json:"seed"`          // 场景脚本种子
	SlowProb     float64 `json:"slow_prob"`     // 每层注入慢尾的概率
	SlowMinMS    float64 `json:"slow_min_ms"`   // 慢尾工时下限
	SlowMaxMS    float64 `json:"slow_max_ms"`   // 慢尾工时上限
	WorstN       int     `json:"worst_n"`       // 最坏路径样本数（每方案每模式）
	WorstWorkMS  float64 `json:"worst_work_ms"` // 最坏路径每层工时（大于任何授予）
	CalibSamples int     `json:"calib_samples"` // 每层校准样本数
	OverheadN    int     `json:"overhead_n"`    // 空链开销样本数
	OutDir       string  `json:"out_dir"`
}

// DefaultConfig 返回题设规模的默认配置。
func DefaultConfig() Config {
	return Config{
		CapMS:        800,
		GuardMS:      10,
		ReserveMS:    25,
		FloorsMS:     []int64{50, 50, 200},
		Requests:     1200,
		Workers:      32,
		Seed:         20261202,
		SlowProb:     0.12,
		SlowMinMS:    180,
		SlowMaxMS:    720,
		WorstN:       24,
		WorstWorkMS:  900,
		CalibSamples: 4000,
		OverheadN:    2000,
	}
}

// Script 是固定种子生成的场景脚本：Work[req][layer] 为该层真实工时（ms），
// Slow 标记该层是否命中慢尾注入。所有方案回放同一脚本。
type Script struct {
	Work [][LayerCount]float64
	Slow [][LayerCount]bool
}

// BuildScript 生成确定性场景脚本。
func BuildScript(cfg Config, profiles []Profile) *Script {
	rng := rand.New(rand.NewSource(cfg.Seed))
	sc := &Script{
		Work: make([][LayerCount]float64, cfg.Requests),
		Slow: make([][LayerCount]bool, cfg.Requests),
	}
	for i := 0; i < cfg.Requests; i++ {
		for l := 0; l < LayerCount; l++ {
			p := profiles[l]
			if rng.Float64() < cfg.SlowProb {
				sc.Slow[i][l] = true
				sc.Work[i][l] = cfg.SlowMinMS + rng.Float64()*(cfg.SlowMaxMS-cfg.SlowMinMS)
			} else {
				w := p.MeanMS + rng.NormFloat64()*p.StdMS
				if w < p.MinMS {
					w = p.MinMS
				}
				if w > p.MaxMS {
					w = p.MaxMS
				}
				sc.Work[i][l] = w
			}
		}
	}
	return sc
}

// Sample 是单次请求的实测记录。
type Sample struct {
	Scheme    string              `json:"scheme"`
	Mode      string              `json:"mode"`
	Req       int                 `json:"req"`
	Worker    int                 `json:"worker"`
	LatencyMS float64             `json:"latency_ms"`
	OverCap   bool                `json:"over_cap"`
	LayerMS   [LayerCount]float64 `json:"layer_ms"`
	Timeout   [LayerCount]bool    `json:"timeout"`
	Slow      [LayerCount]bool    `json:"slow"`
}

// Stats 是一组样本的汇总统计。
type Stats struct {
	Scheme        string  `json:"scheme"`
	Mode          string  `json:"mode"`
	SharesMS      []int64 `json:"shares_ms"`
	SumMS         int64   `json:"sum_ms"`
	N             int     `json:"n"`
	Workers       int     `json:"workers"`
	ElapsedMS     float64 `json:"elapsed_ms"` // 整组并发压测墙钟
	QPS           float64 `json:"qps"`        // N / Elapsed(秒)
	MeanMS        float64 `json:"mean_ms"`
	MinMS         float64 `json:"min_ms"`
	P50MS         float64 `json:"p50_ms"`
	P95MS         float64 `json:"p95_ms"`
	P99MS         float64 `json:"p99_ms"`
	P999MS        float64 `json:"p999_ms"`
	MaxMS         float64 `json:"max_ms"`
	OverCapN      int     `json:"over_cap_n"`
	OverCapPct    float64 `json:"over_cap_pct"`
	TimeoutStages int     `json:"timeout_stages"`
	SlowRequests  int     `json:"slow_requests"`
	SlowOverCapN  int     `json:"slow_over_cap_n"`
}

// CalibLayer 是单层正常负载的校准统计。
type CalibLayer struct {
	Name    string  `json:"name"`
	N       int     `json:"n"`
	MeanMS  float64 `json:"mean_ms"`
	P50MS   float64 `json:"p50_ms"`
	P95MS   float64 `json:"p95_ms"`
	P99MS   float64 `json:"p99_ms"`
	MaxMS   float64 `json:"max_ms"`
	FloorMS int64   `json:"floor_ms"`
	Covered bool    `json:"floor_covers_p99"`
}

// IntervalRow 是一层的可行分配区间。
type IntervalRow struct {
	Layer   string `json:"layer"`
	FloorMS int64  `json:"floor_ms"`
	LoMS    int64  `json:"lo_ms"`
	HiMS    int64  `json:"hi_ms"`
}

// ModelProofRow 是确定性核算（不依赖时钟）的证明行。
type ModelProofRow struct {
	Scheme     string  `json:"scheme"`
	Mode       string  `json:"mode"`
	SharesMS   []int64 `json:"shares_ms"`
	TotalMS    float64 `json:"total_ms"`
	GrantedMS  []int64 `json:"granted_ms"`
	OccupiedMS []int64 `json:"occupied_ms"`
	Timeout    []bool  `json:"timeout"`
	BudgetHit  bool    `json:"budget_hit"`
	OverCap    bool    `json:"over_cap"`
}

// Report 是写入 records.json 的完整结果。
type Report struct {
	GeneratedAt   string          `json:"generated_at"`
	Tool          string          `json:"tool"`
	Config        Config          `json:"config"`
	CapMS         float64         `json:"cap_ms"`
	FloorsMS      []int64         `json:"floors_ms"`
	IntervalCapMS int64           `json:"interval_cap_ms"`
	Intervals     []IntervalRow   `json:"intervals"`
	Schemes       []SchemeDef     `json:"schemes"`
	Calibration   []CalibLayer    `json:"calibration"`
	Overhead      *Stats          `json:"overhead"`
	Stress        []Stats         `json:"stress"`
	Worst         []Stats         `json:"worst"`
	ModelProof    []ModelProofRow `json:"model_proof"`
}

// SchemeDef 是方案定义与可行性判定。
type SchemeDef struct {
	Name     string  `json:"name"`
	Note     string  `json:"note"`
	SharesMS []int64 `json:"shares_ms"`
	SumMS    int64   `json:"sum_ms"`
	Feasible bool    `json:"feasible"`
}

// Run 执行完整实验并写出全部产物。
func Run(cfg Config) error {
	if cfg.OutDir == "" {
		cfg.OutDir = "artifacts/budget"
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return fmt.Errorf("mkdir out: %w", err)
	}
	profiles := DefaultProfiles()
	schemes := DefaultSchemes()
	floors := DefaultFloors()
	capB := time.Duration(cfg.CapMS * float64(time.Millisecond))
	intervalCap := capB - time.Duration(cfg.ReserveMS*float64(time.Millisecond))

	script := BuildScript(cfg, profiles)

	// 1) 校准：各层正常负载分位数，验证下限取值。
	calib := calibrate(cfg, profiles, cfg.FloorsMS)

	// 2) 空链开销测量。
	overhead := measureOverhead(cfg, schemes[2]) // 用 S3 份额，工时全 0

	// 3) 四方案 × 两模式压测（同一脚本回放）。
	var stressSamples []Sample
	var stressStats []Stats
	for _, s := range schemes {
		for _, mode := range []budget.Mode{budget.NaiveIndependent, budget.PropagatedRemaining} {
			samples, elapsed := runConcurrent(cfg, s, mode, script, cfg.Requests, script.Work[:cfg.Requests])
			st := summarize(s, mode, cfg.CapMS, cfg.Workers, elapsed, samples)
			stressSamples = append(stressSamples, samples...)
			stressStats = append(stressStats, st)
		}
	}

	// 4) 最坏路径实测：每层工时 WorstWorkMS（大于所有授予），四方案 × 两模式。
	worstScript := &Script{
		Work: make([][LayerCount]float64, cfg.WorstN),
		Slow: make([][LayerCount]bool, cfg.WorstN),
	}
	for i := 0; i < cfg.WorstN; i++ {
		for l := 0; l < LayerCount; l++ {
			worstScript.Work[i][l] = cfg.WorstWorkMS
			worstScript.Slow[i][l] = true
		}
	}
	var worstStats []Stats
	var worstSamples []Sample
	for _, s := range schemes {
		for _, mode := range []budget.Mode{budget.NaiveIndependent, budget.PropagatedRemaining} {
			samples, elapsed := runConcurrent(cfg, s, mode, worstScript, cfg.WorstN, worstScript.Work[:cfg.WorstN])
			worstSamples = append(worstSamples, samples...)
			worstStats = append(worstStats, summarize(s, mode, cfg.CapMS, cfg.Workers, elapsed, samples))
		}
	}

	// 5) 确定性核算证明（与实测同参数）。
	var proof []ModelProofRow
	proofWork := []time.Duration{
		time.Duration(cfg.WorstWorkMS * float64(time.Millisecond)),
		time.Duration(cfg.WorstWorkMS * float64(time.Millisecond)),
		time.Duration(cfg.WorstWorkMS * float64(time.Millisecond)),
	}
	for _, s := range schemes {
		for _, mode := range []budget.Mode{budget.NaiveIndependent, budget.PropagatedRemaining} {
			m := budget.ModelChain(s.Shares, proofWork, mode, capB)
			row := ModelProofRow{
				Scheme:     s.Name,
				Mode:       mode.String(),
				SharesMS:   budget.MS(s.Shares),
				TotalMS:    float64(m.Total) / float64(time.Millisecond),
				GrantedMS:  budget.MS(m.Granted),
				OccupiedMS: budget.MS(m.Occupied),
				Timeout:    m.TimedOut,
				BudgetHit:  m.BudgetHit,
				OverCap:    m.Total > capB,
			}
			proof = append(proof, row)
		}
	}

	// 6) 区间与方案可行性。
	intervalRows := make([]IntervalRow, 0, LayerCount)
	layerNames := []string{"auth(鉴权)", "ratelimit(限流)", "downstream(下游)"}
	for i := 0; i < LayerCount; i++ {
		lo, hi, ok := budget.Interval(i, floors, intervalCap)
		if !ok {
			return fmt.Errorf("第 %d 层可行区间为空", i+1)
		}
		intervalRows = append(intervalRows, IntervalRow{
			Layer: layerNames[i], FloorMS: cfg.FloorsMS[i],
			LoMS: lo.Milliseconds(), HiMS: hi.Milliseconds(),
		})
	}
	schemeDefs := make([]SchemeDef, 0, len(schemes))
	for _, s := range schemes {
		schemeDefs = append(schemeDefs, SchemeDef{
			Name: s.Name, Note: s.Note, SharesMS: budget.MS(s.Shares),
			SumMS:    s.Sum().Milliseconds(),
			Feasible: budget.Feasible(s.Shares, floors, intervalCap),
		})
	}

	rep := Report{
		GeneratedAt:   time.Now().Format(time.RFC3339),
		Tool:          "gosvc internal/budgetbench",
		Config:        cfg,
		CapMS:         cfg.CapMS,
		FloorsMS:      cfg.FloorsMS,
		IntervalCapMS: intervalCap.Milliseconds(),
		Intervals:     intervalRows,
		Schemes:       schemeDefs,
		Calibration:   calib,
		Overhead:      overhead,
		Stress:        stressStats,
		Worst:         worstStats,
		ModelProof:    proof,
	}

	if err := writeJSON(filepath.Join(cfg.OutDir, "records.json"), rep); err != nil {
		return err
	}
	if err := writeSamplesCSV(filepath.Join(cfg.OutDir, "stress-samples.csv"), stressSamples); err != nil {
		return err
	}
	if err := writeSamplesCSV(filepath.Join(cfg.OutDir, "worst-case.csv"), worstSamples); err != nil {
		return err
	}
	if err := writeMarkdown(filepath.Join(cfg.OutDir, "table.md"), rep); err != nil {
		return err
	}

	printConsole(rep)
	return nil
}

// runConcurrent 用 Workers 个 goroutine 并发回放脚本前 n 条请求，
// 返回全部样本与整组墙钟耗时。
func runConcurrent(cfg Config, s budget.Scheme, mode budget.Mode, sc *Script, n int, work [][LayerCount]float64) ([]Sample, time.Duration) {
	jobs := make(chan int, n)
	for i := 0; i < n; i++ {
		jobs <- i
	}
	close(jobs)

	start := time.Now()
	var wg sync.WaitGroup
	perWorker := make([][]Sample, cfg.Workers)
	for w := 0; w < cfg.Workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			out := make([]Sample, 0, n/cfg.Workers+1)
			for req := range jobs {
				out = append(out, executeRequest(s, mode, cfg.CapMS, cfg.GuardMS, work[req], sc.Slow[req], req, worker))
			}
			perWorker[worker] = out
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(start)

	total := 0
	for _, p := range perWorker {
		total += len(p)
	}
	samples := make([]Sample, 0, total)
	for _, p := range perWorker {
		samples = append(samples, p...)
	}
	return samples, elapsed
}

// executeRequest 真实跑一条三层串行链并计时。
// 传播模式下共享截止取 B−guard，把计时器/调度超调包在 800ms 红线内。
func executeRequest(s budget.Scheme, mode budget.Mode, capMS, guardMS float64, work [LayerCount]float64, slow [LayerCount]bool, req, worker int) Sample {
	capD := time.Duration(capMS * float64(time.Millisecond))
	var b *budget.Budget
	if mode == budget.PropagatedRemaining {
		guardD := time.Duration(guardMS * float64(time.Millisecond))
		if guardD >= capD {
			guardD = 0
		}
		b = budget.New(capD - guardD)
	}
	t0 := time.Now()
	var layerMS [LayerCount]float64
	var timedOut [LayerCount]bool
	for i := 0; i < LayerCount; i++ {
		grant := s.Shares[i]
		if mode == budget.PropagatedRemaining {
			grant = b.LayerTimeout(s.Shares[i], time.Now())
			if grant < 0 {
				grant = 0
			}
		}
		w := time.Duration(work[i] * float64(time.Millisecond))
		occ, to := runStage(w, grant)
		layerMS[i] = float64(occ) / float64(time.Millisecond)
		timedOut[i] = to
	}
	lat := float64(time.Since(t0)) / float64(time.Millisecond)
	return Sample{
		Scheme: s.Name, Mode: mode.String(), Req: req, Worker: worker,
		LatencyMS: lat, OverCap: lat > capMS, LayerMS: layerMS,
		Timeout: timedOut, Slow: slow,
	}
}

// runStage 执行一层的模拟工时 work，并用 grant 作为该层超时上限。
// 工作 goroutine 随超时 ctx 取消，不泄漏。返回真实占用与是否超时。
func runStage(work, grant time.Duration) (time.Duration, bool) {
	start := time.Now()
	if grant <= 0 {
		return 0, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), grant)
	defer cancel()
	done := make(chan struct{})
	go func() {
		t := time.NewTimer(work)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
		}
		close(done)
	}()
	select {
	case <-done:
		return time.Since(start), false
	case <-ctx.Done():
		return time.Since(start), true
	}
}

func summarize(s budget.Scheme, mode budget.Mode, capMS float64, workers int, elapsed time.Duration, samples []Sample) Stats {
	lat := make([]float64, len(samples))
	st := Stats{
		Scheme: s.Name, Mode: mode.String(), SharesMS: budget.MS(s.Shares), SumMS: s.Sum().Milliseconds(),
		N: len(samples), Workers: workers, ElapsedMS: float64(elapsed) / float64(time.Millisecond),
	}
	if elapsed > 0 {
		st.QPS = float64(len(samples)) / elapsed.Seconds()
	}
	slowReq := map[int]bool{}
	timeoutStages := 0
	for i, sm := range samples {
		lat[i] = sm.LatencyMS
		if sm.OverCap {
			st.OverCapN++
		}
		for l := 0; l < LayerCount; l++ {
			if sm.Timeout[l] {
				timeoutStages++
			}
			if sm.Slow[l] {
				slowReq[sm.Req] = true
			}
		}
	}
	st.TimeoutStages = timeoutStages
	st.SlowRequests = len(slowReq)
	for _, sm := range samples {
		if sm.OverCap && slowReq[sm.Req] {
			st.SlowOverCapN++
		}
	}
	sort.Float64s(lat)
	st.MeanMS = mean(lat)
	st.MinMS = lat[0]
	st.MaxMS = lat[len(lat)-1]
	st.P50MS = budget.PercentileSorted(lat, 50)
	st.P95MS = budget.PercentileSorted(lat, 95)
	st.P99MS = budget.PercentileSorted(lat, 99)
	st.P999MS = budget.PercentileSorted(lat, 99.9)
	if st.N > 0 {
		st.OverCapPct = float64(st.OverCapN) / float64(st.N) * 100
	}
	return st
}

func calibrate(cfg Config, profiles []Profile, floors []int64) []CalibLayer {
	out := make([]CalibLayer, 0, LayerCount)
	for l, p := range profiles {
		rng := rand.New(rand.NewSource(cfg.Seed + int64(l) + 1))
		vals := make([]float64, cfg.CalibSamples)
		for i := range vals {
			w := p.MeanMS + rng.NormFloat64()*p.StdMS
			w = clampF(w, p.MinMS, p.MaxMS)
			vals[i] = w
		}
		sort.Float64s(vals)
		p99 := budget.PercentileSorted(vals, 99)
		floor := floors[l]
		out = append(out, CalibLayer{
			Name: p.Name, N: cfg.CalibSamples, MeanMS: mean(vals),
			P50MS: budget.PercentileSorted(vals, 50), P95MS: budget.PercentileSorted(vals, 95),
			P99MS: p99, MaxMS: vals[len(vals)-1], FloorMS: floor,
			Covered: p99 <= float64(floor),
		})
	}
	return out
}

func measureOverhead(cfg Config, s budget.Scheme) *Stats {
	sc := &Script{
		Work: make([][LayerCount]float64, cfg.OverheadN),
		Slow: make([][LayerCount]bool, cfg.OverheadN),
	}
	// 工时全 0：测量三层计时器/goroutine/调度骨架本身的开销。
	samples, elapsed := runConcurrent(cfg, s, budget.PropagatedRemaining, sc, cfg.OverheadN, sc.Work[:cfg.OverheadN])
	st := summarize(s, budget.PropagatedRemaining, cfg.CapMS, cfg.Workers, elapsed, samples)
	st.Scheme = "overhead-empty-chain"
	st.Mode = "propagated-remaining"
	return &st
}

func mean(v []float64) float64 {
	var sum float64
	for _, x := range v {
		sum += x
	}
	return sum / float64(len(v))
}

func clampF(x, lo, hi float64) float64 {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

func writeJSON(path string, v any) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeSamplesCSV(path string, samples []Sample) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := []string{"scheme", "mode", "req", "worker", "latency_ms", "over_cap",
		"layer1_ms", "layer2_ms", "layer3_ms", "t1", "t2", "t3", "slow1", "slow2", "slow3"}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, s := range samples {
		row := []string{
			s.Scheme, s.Mode,
			fmt.Sprintf("%d", s.Req), fmt.Sprintf("%d", s.Worker),
			fmt.Sprintf("%.3f", s.LatencyMS), fmt.Sprintf("%t", s.OverCap),
			fmt.Sprintf("%.3f", s.LayerMS[0]), fmt.Sprintf("%.3f", s.LayerMS[1]), fmt.Sprintf("%.3f", s.LayerMS[2]),
			fmt.Sprintf("%t", s.Timeout[0]), fmt.Sprintf("%t", s.Timeout[1]), fmt.Sprintf("%t", s.Timeout[2]),
			fmt.Sprintf("%t", s.Slow[0]), fmt.Sprintf("%t", s.Slow[1]), fmt.Sprintf("%t", s.Slow[2]),
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func printConsole(rep Report) {
	fmt.Printf("== budget bench @ %s ==\n", rep.GeneratedAt)
	fmt.Printf("cap B=%.0fms guard g=%.0fms reserve δ=%.0fms interval cap=%dms  requests/scheme/mode=%d workers=%d seed=%d\n",
		rep.CapMS, rep.Config.GuardMS, rep.Config.ReserveMS, rep.IntervalCapMS, rep.Config.Requests, rep.Config.Workers, rep.Config.Seed)
	fmt.Println("\n[stress] naive-independent (status quo)")
	for _, st := range rep.Stress {
		if st.Mode == budget.NaiveIndependent.String() {
			fmt.Printf("  %-22s shares=%-18v sum=%-5d qps=%6.0f mean=%8.2f p95=%8.2f p99=%8.2f max=%9.2f over800=%4d (%.2f%%)\n",
				st.Scheme, intsToStr(st.SharesMS), st.SumMS, st.QPS, st.MeanMS, st.P95MS, st.P99MS, st.MaxMS, st.OverCapN, st.OverCapPct)
		}
	}
	fmt.Println("\n[stress] propagated-remaining (fix)")
	for _, st := range rep.Stress {
		if st.Mode == budget.PropagatedRemaining.String() {
			fmt.Printf("  %-22s shares=%-18v sum=%-5d qps=%6.0f mean=%8.2f p95=%8.2f p99=%8.2f max=%9.2f over800=%4d (%.2f%%)\n",
				st.Scheme, intsToStr(st.SharesMS), st.SumMS, st.QPS, st.MeanMS, st.P95MS, st.P99MS, st.MaxMS, st.OverCapN, st.OverCapPct)
		}
	}
	fmt.Println("\n[worst-case live] work=900ms/layer")
	for _, st := range rep.Worst {
		fmt.Printf("  %-22s %-24s qps=%6.1f mean=%8.2f p50=%8.2f max=%9.2f over800=%d/%d\n",
			st.Scheme, st.Mode, st.QPS, st.MeanMS, st.P50MS, st.MaxMS, st.OverCapN, st.N)
	}
	fmt.Println("\n[model proof] deterministic")
	for _, r := range rep.ModelProof {
		fmt.Printf("  %-22s %-24s total=%8.1fms budgetHit=%-5v overCap=%v\n", r.Scheme, r.Mode, r.TotalMS, r.BudgetHit, r.OverCap)
	}
	fmt.Printf("\noutputs: %s\n", rep.Config.OutDir)
}

func intsToStr(xs []int64) string {
	s := "["
	for i, x := range xs {
		if i > 0 {
			s += ","
		}
		s += fmt.Sprintf("%d", x)
	}
	return s + "]"
}

// Ensure filepath imported even if platform quirks.
var _ = filepath.Join
