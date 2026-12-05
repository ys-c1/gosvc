package latency

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// HitSweepRow 是命中率扫描中一个命中率档位的实测结果。
type HitSweepRow struct {
	HitRate     float64 `json:"hitRate"`
	N           int     `json:"n"`
	MeanLatency float64 `json:"meanLatencyMs"`
	SE          float64 `json:"seMs"`
	StepDelta   float64 `json:"stepDeltaMs"` // 相对上一档（命中率高 0.1）的均值增量
	LawPred     float64 `json:"lawPredMs"`   // 乘积模型预测：Base+E[S/W]+(1-h)T_o
}

// FamilyRow 是反例族中一个混淆强度档位的结果。
type FamilyRow struct {
	G              float64 `json:"confoundG"`
	Seed           int64   `json:"seed"`
	N              int     `json:"n"`
	K              int     `json:"buckets"`
	BinSlope       float64 `json:"binMeanSlopeMsPerOctave"`
	FirstMean      float64 `json:"firstBinMeanMs"`
	LastMean       float64 `json:"lastBinMeanMs"`
	LastMinusFirst float64 `json:"lastMinusFirstMs"`
	MinBinIndex    int     `json:"minMeanBinIndex"`
	LastIsLowest   bool    `json:"largestBucketIsLowest"`
	Reversal       bool    `json:"sizeOrderReversed"`
	BetaBase       float64 `json:"decompBaseMs"`
	BetaSize       float64 `json:"decompSizePerMs"`
	BetaMiss       float64 `json:"decompMissOriginMs"`
	DecompR2       float64 `json:"decompR2"`
}

// KSweepRow 是粒度扫描中一个桶数档位的结果。
type KSweepRow struct {
	K               int     `json:"k"`
	WidthX          float64 `json:"widthOctaves"`
	NMin            int     `json:"minBinN"`
	NMed            float64 `json:"medianBinN"`
	PooledSD        float64 `json:"pooledSdMs"`
	SEMedian        float64 `json:"medianBinSeMs"`
	SEContrast      float64 `json:"medianContrastSeMs"`
	SignifThreshold float64 `json:"alphaThresholdMs"` // z_(1-α/2)·对比SE：α=0.05 检出线
	PowerThreshold  float64 `json:"powerThresholdMs"` // c·对比SE：80% 功效所需最小对比
	MedAdjContrast  float64 `json:"medianTrueAdjContrastMs"`
	MaxAdjContrast  float64 `json:"maxTrueAdjContrastMs"`
	NoiseMasked     bool    `json:"medianContrastMaskedByNoise"`
	MissFraction    float64 `json:"designMissFractionRho"`  // 闭式 ρ=max(0,1−ℓK/R)
	ExactRho        float64 `json:"exactIntegratedMissRho"` // 矩形探针经实际分桶积分的稀释份额
	SignFlipRate    float64 `json:"adjacentSignFlipRateMC"`
	Verdict         string  `json:"verdict"`
}

// Bounds 是分桶粒度可行区间的闭式解。
type Bounds struct {
	Alpha        float64 `json:"alpha"`
	Power        float64 `json:"power"`
	ZAlpha       float64 `json:"zAlpha"`
	ZBeta        float64 `json:"zBeta"`
	C            float64 `json:"cSum"`
	Sigma        float64 `json:"sigmaMeasuredMs"`
	Delta        float64 `json:"minContrastMs"`
	FloorN       int     `json:"minSamplesPerBinFloor"`
	NMinPower    int     `json:"nMinFromPower"`
	KMaxPower    int     `json:"kMaxFromPower"`
	KMaxFloor    int     `json:"kMaxFromFloor"`
	KMax         int     `json:"kUpperBound"`
	RangeX       float64 `json:"rangeOctaves"`
	FeatureWidth float64 `json:"featureWidthOctaves"`
	MissTol      float64 `json:"maxMissFractionEps"`
	KMinMiss     int     `json:"kLowerBoundFromMiss"`
	FeasibleLo   int     `json:"feasibleKLo"`
	FeasibleHi   int     `json:"feasibleKHi"`
	NonEmpty     bool    `json:"intervalNonEmpty"`
}

// Analysis 是整条流水线的全部结果（报告与 JSON 都从它渲染，保证同源）。
type Analysis struct {
	GeneratedAt    string        `json:"generatedAt"`
	Main           GenParams     `json:"mainParams"`
	Gran           GenParams     `json:"granParams"`
	MainBins       []Bin         `json:"mainBinsK8"`
	MainNaiveSlope float64       `json:"mainRequestLevelSlopeMsPerOctave"`
	MainBinSlope   float64       `json:"mainBinMeanSlopeMsPerOctave"`
	MainDecomp     []float64     `json:"mainDecompBeta"`
	MainDecompR2   float64       `json:"mainDecompR2"`
	HitSweep       []HitSweepRow `json:"hitRateSweep"`
	LawSlope       float64       `json:"lawFittedSlopeMsPerHitUnit"`
	LawIntercept   float64       `json:"lawFittedInterceptMs"`
	LawR2          float64       `json:"lawR2"`
	Family         []FamilyRow   `json:"counterexampleFamily"`
	Bounds         Bounds        `json:"granularityBounds"`
	Stratified     Bounds        `json:"boundsAfterCacheStratification"`
	CacheResidSD   float64       `json:"cacheStratifiedResidualSdMs"`
	KSweep         []KSweepRow   `json:"granularityKSweep"`
	MCReps         int           `json:"mcReplicates"`
	Notes          []string      `json:"notes"`
}

// Pipeline 跑完整分析。mcReps 是蒙特卡洛重复次数（测试可调小）。
func Pipeline(mcReps int) *Analysis {
	if mcReps <= 0 {
		mcReps = 80
	}
	a := &Analysis{GeneratedAt: time.Now().Format("2006-01-02 15:04:05 MST"), MCReps: mcReps}

	// ---- 1) 主反例：体大小分桶，最大桶均值最低 ----
	a.Main = DefaultMain()
	mainRows := Generate(a.Main)
	R := a.Main.RangeX()
	a.MainBins = Bucketize(mainRows, 8, R)
	xs := make([]float64, len(mainRows))
	ys := make([]float64, len(mainRows))
	pred := make([][]float64, len(mainRows))
	for i, q := range mainRows {
		xs[i] = q.X
		ys[i] = q.Latency
		pred[i] = []float64{a.Main.SizeTerm(q.Size), q.Miss}
	}
	a.MainNaiveSlope, _, _ = LinearFit(xs, ys)
	centers := make([]float64, len(a.MainBins))
	means := make([]float64, len(a.MainBins))
	for i, b := range a.MainBins {
		centers[i] = b.CenterX
		means[i] = b.Mean
	}
	a.MainBinSlope, _, _ = LinearFit(centers, means)
	a.MainDecomp, a.MainDecompR2 = OLSFit(pred, ys)
	// 按缓存状态分解后的残差 SD：这是“先按 cache_hit 分层”后再做体分桶的噪声水平。
	var ssRes float64
	for _, q := range mainRows {
		predLat := a.MainDecomp[0] + a.MainDecomp[1]*a.Main.SizeTerm(q.Size) + a.MainDecomp[2]*q.Miss
		d := q.Latency - predLat
		ssRes += d * d
	}
	a.CacheResidSD = math.Sqrt(ssRes / float64(len(mainRows)-3))

	// ---- 2) 命中率定律扫描：h 每降 0.1，均值上升 0.1*T_o ----
	a.HitSweep = hitRateSweep()
	hs := make([]float64, len(a.HitSweep))
	hm := make([]float64, len(a.HitSweep))
	for i, r := range a.HitSweep {
		hs[i] = r.HitRate
		hm[i] = r.MeanLatency
	}
	a.LawSlope, a.LawIntercept, a.LawR2 = LinearFit(hs, hm)

	// ---- 3) 反例族：混淆强度 g 从 0 到 1，朴素体大小排序整体反转 ----
	a.Family = counterexampleFamily()

	// ---- 4) 粒度可行区间 + 粗/细对照 + 符号翻转蒙特卡洛 ----
	gran := DefaultGranular()
	a.Gran = gran
	granRows := Generate(gran)
	sigma := PooledSD(Bucketize(granRows, 16, R))
	cfg := GranConfig{
		N: gran.N, Sigma: sigma, Delta: 6.0, Alpha: 0.05, Power: 0.80,
		FloorN: 30, RangeX: R, FeatureWidth: 1.0, MissTol: 0.10,
	}
	a.Bounds = SolveBounds(cfg)
	cfgStrat := cfg
	cfgStrat.Sigma = a.CacheResidSD
	a.Stratified = SolveBounds(cfgStrat)
	a.KSweep = granularSweep(gran, granRows, cfg, a.Bounds, mcReps)

	a.Notes = []string{
		"所有耗时单位为 ms，体大小单位为字节；带宽 128 MB/s=128000 B/ms。",
		"数据由 internal/latency 按固定种子生成，go run ./cmd/bucketlab 可逐位复现表格。",
		"朴素按体大小分桶只给相关；因果分解 L~S/W+未命中 才把体传输项与回源项分开。",
	}
	return a
}

// GranConfig 是粒度区间求解的工程参数（公差显式声明，不事后调参）。
type GranConfig struct {
	N            int
	Sigma        float64
	Delta        float64 // 需要分辨的最小桶间对比 ms
	Alpha        float64
	Power        float64
	FloorN       int // 单桶样本硬下限
	RangeX       float64
	FeatureWidth float64 // 目标局部差异的尺度 ℓ（X 八度数）
	MissTol      float64 // 允许的最大漏判占比 ε
}

// SolveBounds 解可行区间：
//
//	样本（噪声）上界：两桶均值对比 δ 的检测功效要求
//	  n_min = ceil(2 σ² (z_{1-α/2}+z_{1-β})² / δ²)，K ≤ floor(N/n_min)；
//	  另有单桶硬样本下限 K ≤ floor(N/n_floor)。取两者更小者为 K 上界。
//	漏判（粗化）下界：尺度 ℓ 的差异被宽度 w=R/K 的桶平均稀释，
//	  保留率 A(K)=min(1, ℓK/R)，漏判占比 ρ=1−A；要求 ρ≤ε
//	  => K ≥ ceil((1−ε) R/ℓ)。
func SolveBounds(c GranConfig) Bounds {
	zA := NormQuantile(1 - c.Alpha/2)
	zB := NormQuantile(c.Power)
	cc := zA + zB
	nMin := int(math.Ceil(2 * c.Sigma * c.Sigma * cc * cc / (c.Delta * c.Delta)))
	if nMin < 1 {
		nMin = 1
	}
	kMaxPower := c.N / nMin
	kMaxFloor := c.N / c.FloorN
	kMax := kMaxPower
	if kMaxFloor < kMax {
		kMax = kMaxFloor
	}
	kMinMiss := int(math.Ceil((1 - c.MissTol) * c.RangeX / c.FeatureWidth))
	b := Bounds{
		Alpha: c.Alpha, Power: c.Power, ZAlpha: zA, ZBeta: zB, C: cc,
		Sigma: c.Sigma, Delta: c.Delta, FloorN: c.FloorN, NMinPower: nMin,
		KMaxPower: kMaxPower, KMaxFloor: kMaxFloor, KMax: kMax,
		RangeX: c.RangeX, FeatureWidth: c.FeatureWidth, MissTol: c.MissTol,
		KMinMiss: kMinMiss, FeasibleLo: kMinMiss, FeasibleHi: kMax,
		NonEmpty: kMinMiss <= kMax,
	}
	return b
}

func hitRateSweep() []HitSweepRow {
	levels := []float64{0.90, 0.80, 0.70, 0.60, 0.50, 0.40, 0.30}
	out := make([]HitSweepRow, 0, len(levels))
	var prevMean float64
	for i, h := range levels {
		p := DefaultMain()
		p.N = 4000
		p.Seed = int64(5000 + i*101)
		p.H0, p.H1, p.Gradient = h, h, 1
		rows := Generate(p)
		bins := Bucketize(rows, 1, p.RangeX()) // 单桶即全体
		b := bins[0]
		meanSizeTerm := 0.0
		for _, q := range rows {
			meanSizeTerm += p.SizeTerm(q.Size)
		}
		meanSizeTerm /= float64(len(rows))
		law := p.BaseMS + meanSizeTerm + (1-h)*p.OriginMS
		row := HitSweepRow{HitRate: h, N: len(rows), MeanLatency: b.Mean, SE: b.SE, LawPred: law}
		if i > 0 {
			row.StepDelta = b.Mean - prevMean
		}
		prevMean = b.Mean
		out = append(out, row)
	}
	return out
}

func counterexampleFamily() []FamilyRow {
	gs := []float64{0, 0.25, 0.5, 0.75, 1}
	out := make([]FamilyRow, 0, len(gs))
	for i, g := range gs {
		p := DefaultMain()
		p.N = 4000
		p.Gradient = g
		p.Seed = int64(7000 + i*977)
		rows := Generate(p)
		k := 8
		bins := Bucketize(rows, k, p.RangeX())
		centers := make([]float64, k)
		means := make([]float64, k)
		minIdx := 0
		for j, b := range bins {
			centers[j] = b.CenterX
			means[j] = b.Mean
			if b.Mean < means[minIdx] {
				minIdx = j
			}
		}
		slope, _, _ := LinearFit(centers, means)
		pred := make([][]float64, len(rows))
		y := make([]float64, len(rows))
		for j, q := range rows {
			pred[j] = []float64{p.SizeTerm(q.Size), q.Miss}
			y[j] = q.Latency
		}
		beta, r2 := OLSFit(pred, y)
		row := FamilyRow{
			G: g, Seed: p.Seed, N: p.N, K: k,
			BinSlope: slope, FirstMean: bins[0].Mean, LastMean: bins[k-1].Mean,
			LastMinusFirst: bins[k-1].Mean - bins[0].Mean,
			MinBinIndex:    minIdx, LastIsLowest: minIdx == k-1,
			Reversal: bins[k-1].Mean < bins[0].Mean,
			DecompR2: r2,
		}
		if beta != nil {
			row.BetaBase, row.BetaSize, row.BetaMiss = beta[0], beta[1], beta[2]
		}
		out = append(out, row)
	}
	return out
}

func granularSweep(gran GenParams, granRows []Request, cfg GranConfig, b Bounds, reps int) []KSweepRow {
	ks := []int{4, 8, 16, 32, 64, 128, 256}
	zA := NormQuantile(1 - cfg.Alpha/2)
	// 每个重复生成一份主曲线数据，在所有 K 上复用，估计相邻符号翻转率。
	flip := make(map[int]float64)
	flipPairs := make(map[int]int)
	for rep := 0; rep < reps; rep++ {
		p := gran
		p.Seed = gran.Seed + int64(rep)
		rows := Generate(p)
		for _, k := range ks {
			bins := Bucketize(rows, k, cfg.RangeX)
			trueMeans := trueBinMeans(p, k)
			flips, pairs := adjacentSignFlips(bins, trueMeans)
			flip[k] += float64(flips)
			flipPairs[k] += pairs
		}
	}
	// 漏判稀释的精确核算：矩形差异探针（尺度 ℓ、幅度 δ_f）经实际分桶算子后，
	// 最强桶均值能保留多少对比；ExactRho=1−保留率，即被桶平均抹掉的份额。
	probe := Feature{Center: 8, Width: cfg.FeatureWidth, Amp: 6, Shape: FeatureRect}
	out := make([]KSweepRow, 0, len(ks))
	for _, k := range ks {
		bins := Bucketize(granRows, k, cfg.RangeX) // 展示用固定窗口数据
		ns := make([]int, len(bins))
		ses := make([]float64, len(bins))
		for i, bn := range bins {
			ns[i] = bn.N
			ses[i] = bn.SE
		}
		nMin := MinBinN(bins)
		nMed := medianInt(ns)
		seMed := medianFloat(ses)
		var adjSE []float64
		for i := 0; i+1 < len(bins); i++ {
			adjSE = append(adjSE, math.Hypot(bins[i].SE, bins[i+1].SE))
		}
		seContrast := medianFloat(adjSE)
		sigThr := zA * seContrast
		powThr := b.C * seContrast
		trueMeans := trueBinMeans(gran, k)
		var adj []float64
		for i := 0; i+1 < len(trueMeans); i++ {
			adj = append(adj, math.Abs(trueMeans[i+1]-trueMeans[i]))
		}
		medAdj := medianFloat(adj)
		maxAdj := 0.0
		for _, v := range adj {
			if v > maxAdj {
				maxAdj = v
			}
		}
		rhoDesign := math.Max(0, 1-cfg.FeatureWidth*float64(k)/cfg.RangeX)
		exactRho := exactMissRho(probe, k, cfg.RangeX)
		flipRate := 0.0
		if flipPairs[k] > 0 {
			flipRate = flip[k] / float64(flipPairs[k])
		}
		verdict := "可行区间内"
		switch {
		case k < b.KMinMiss:
			verdict = "过粗：漏判占比超过 ε"
		case k > b.KMax:
			verdict = "过细：单桶样本低于功效要求"
		}
		out = append(out, KSweepRow{
			K: k, WidthX: cfg.RangeX / float64(k), NMin: nMin, NMed: nMed,
			PooledSD: PooledSD(bins), SEMedian: seMed, SEContrast: seContrast,
			SignifThreshold: sigThr, PowerThreshold: powThr,
			MedAdjContrast: medAdj, MaxAdjContrast: maxAdj,
			NoiseMasked: medAdj < sigThr, MissFraction: rhoDesign, ExactRho: exactRho,
			SignFlipRate: flipRate, Verdict: verdict,
		})
	}
	return out
}

// exactMissRho 用 256 点积分求矩形探针在 K 个等宽桶中的最大桶均增幅，
// 返回 1−(最大桶均增幅/探针幅度)，即分桶稀释造成的漏判份额（含网格对齐效应）。
func exactMissRho(f Feature, k int, xRange float64) float64 {
	w := xRange / float64(k)
	best := 0.0
	const q = 256
	for i := 0; i < k; i++ {
		lo := float64(i) * w
		sum := 0.0
		for j := 0; j < q; j++ {
			x := lo + w*(float64(j)+0.5)/q
			sum += f.Add(x)
		}
		avg := sum / q
		if avg > best {
			best = avg
		}
	}
	rho := 1 - best/f.Amp
	if rho < 0 {
		rho = 0
	}
	if rho > 1 {
		rho = 1
	}
	return rho
}

// trueBinMeans 用确定性的 64 点平均求每个桶内条件期望曲线的均值（解析真值）。
func trueBinMeans(p GenParams, k int) []float64 {
	R := p.RangeX()
	w := R / float64(k)
	out := make([]float64, k)
	const q = 64
	for i := 0; i < k; i++ {
		lo := float64(i) * w
		sum := 0.0
		for j := 0; j < q; j++ {
			x := lo + w*(float64(j)+0.5)/q
			sum += p.MeanCurve(x)
		}
		out[i] = sum / q
	}
	return out
}

// adjacentSignFlips 统计桶均值相邻差分符号与真值曲线不一致的对数。
func adjacentSignFlips(bins []Bin, trueMeans []float64) (flips, pairs int) {
	for i := 0; i+1 < len(bins); i++ {
		obs := bins[i+1].Mean - bins[i].Mean
		tru := trueMeans[i+1] - trueMeans[i]
		pairs++
		if (obs > 0) != (tru > 0) && obs != 0 && tru != 0 {
			flips++
		}
	}
	return
}

// probeDetected 已移除：漏判改为 exactMissRho 的确定性积分核算。

func medianInt(vs []int) float64 {
	cp := append([]int{}, vs...)
	sort.Ints(cp)
	n := len(cp)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return float64(cp[n/2])
	}
	return float64(cp[n/2-1]+cp[n/2]) / 2
}

func medianFloat(vs []float64) float64 {
	cp := append([]float64{}, vs...)
	sort.Float64s(cp)
	n := len(cp)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return cp[n/2]
	}
	return (cp[n/2-1] + cp[n/2]) / 2
}

// ---- 输出：控制台、Markdown、JSON、CSV ----

// Console 返回终端可读的摘要表。
func (a *Analysis) Console() string {
	var sb strings.Builder
	tw := tabwriter.NewWriter(&sb, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "== 主反例：按请求体大小分 8 桶（N=", a.Main.N, "种子", a.Main.Seed, "） ==")
	fmt.Fprintln(tw, "桶\tX区间(八度)\t体字节区间\tn\t命中率\t均值ms\tSE\t95%CI")
	for _, b := range a.MainBins {
		fmt.Fprintf(tw, "%d\t[%.2f,%.2f]\t%.0f~%.0f\t%d\t%.3f\t%.2f\t%.2f\t[%.1f,%.1f]\n",
			b.Index+1, b.LoX, b.HiX, b.LoBytes, b.HiBytes, b.N, b.HitRate, b.Mean, b.SE, b.CI95Lo, b.CI95Hi)
	}
	fmt.Fprintf(tw, "\n请求级 L~X 朴素斜率 = %.2f ms/八度（虚假的“越大越慢”方向为正）；桶均值斜率 = %.2f。\n",
		a.MainNaiveSlope, a.MainBinSlope)
	if len(a.MainDecomp) == 3 {
		fmt.Fprintf(tw, "因果分解 L = %.2f + %.3f·(S/W) + %.2f·未命中  (R²=%.3f)\n",
			a.MainDecomp[0], a.MainDecomp[1], a.MainDecomp[2], a.MainDecompR2)
	}
	fmt.Fprintln(tw, "\n== 命中率扫描：h 每降 0.10 的平均耗时变化 ==")
	fmt.Fprintln(tw, "h\tn\t实测均值ms\tSE\t档间增量ms\t乘积模型预测ms")
	for _, r := range a.HitSweep {
		fmt.Fprintf(tw, "%.2f\t%d\t%.2f\t%.2f\t%+.2f\t%.2f\n", r.HitRate, r.N, r.MeanLatency, r.SE, r.StepDelta, r.LawPred)
	}
	fmt.Fprintf(tw, "拟合 E[L]=a+b·h：b=%.2f ms（理论 −T_o=−%.0f），R²=%.4f\n", a.LawSlope, a.Main.OriginMS, a.LawR2)
	fmt.Fprintln(tw, "\n== 反例族：混淆强度 g（大体→高命中）扫描 ==")
	fmt.Fprintln(tw, "g\t朴素桶斜率\t首桶均值\t末桶均值\t末-首\t最大均值桶\t末桶最低\t分解β_体\t分解β_未命中")
	for _, r := range a.Family {
		fmt.Fprintf(tw, "%.2f\t%+.2f\t%.1f\t%.1f\t%+.1f\t#%d\t%v\t%.3f\t%.1f\n",
			r.G, r.BinSlope, r.FirstMean, r.LastMean, r.LastMinusFirst, r.MinBinIndex+1, r.LastIsLowest, r.BetaSize, r.BetaMiss)
	}
	b := a.Bounds
	fmt.Fprintln(tw, "\n== 分桶粒度可行区间 ==")
	fmt.Fprintf(tw, "σ(实测桶内)=%.2f ms，δ=%.1f ms，α=%.2f，power=%.2f，z和=%.3f\n", b.Sigma, b.Delta, b.Alpha, b.Power, b.C)
	fmt.Fprintf(tw, "单桶最少样本 n_min=ceil(2σ²c²/δ²)=%d；K上界=min(N/n_min=%d, N/n_floor=%d)=%d\n",
		b.NMinPower, b.KMaxPower, b.KMaxFloor, b.KMax)
	fmt.Fprintf(tw, "漏判容差 ε=%.2f，特征尺度 ℓ=%.1f 八度，R=%.0f => K下界=ceil((1-ε)R/ℓ)=%d\n",
		b.MissTol, b.FeatureWidth, b.RangeX, b.KMinMiss)
	fmt.Fprintf(tw, "可行区间 K ∈ [%d, %d]（非空=%v）\n", b.FeasibleLo, b.FeasibleHi, b.NonEmpty)
	fmt.Fprintln(tw, "\nK\t宽(八度)\tmin n\t中位n\t中位SE\t对比SE\tα阈值\t功效阈值δ*\t真相邻对比中位\t噪声掩盖\tρ设计\tρ积分\t符号翻转MC\t判定")
	for _, r := range a.KSweep {
		fmt.Fprintf(tw, "%d\t%.2f\t%d\t%.0f\t%.2f\t%.2f\t%.2f\t%.2f\t%.2f\t%v\t%.2f\t%.2f\t%.2f\t%s\n",
			r.K, r.WidthX, r.NMin, r.NMed, r.SEMedian, r.SEContrast, r.SignifThreshold, r.PowerThreshold,
			r.MedAdjContrast, r.NoiseMasked, r.MissFraction, r.ExactRho, r.SignFlipRate, r.Verdict)
	}
	tw.Flush()
	return sb.String()
}

// WriteArtifacts 把报告、JSON 与各表 CSV 写到 dir（目录会创建）。
func (a *Analysis) WriteArtifacts(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "bucket-report.md"), []byte(a.Markdown()), 0o644); err != nil {
		return err
	}
	jb, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "bucket-tables.json"), jb, 0o644); err != nil {
		return err
	}
	if err := writeBinsCSV(filepath.Join(dir, "size-buckets-main.csv"), a.MainBins); err != nil {
		return err
	}
	if err := writeHitSweepCSV(filepath.Join(dir, "hitrate-sweep.csv"), a.HitSweep); err != nil {
		return err
	}
	if err := writeFamilyCSV(filepath.Join(dir, "counterexample-family.csv"), a.Family); err != nil {
		return err
	}
	if err := writeKSweepCSV(filepath.Join(dir, "granularity-sweep.csv"), a.KSweep); err != nil {
		return err
	}
	return nil
}

func writeCSVPath(path string, header []string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	if err := w.Write(header); err != nil {
		return err
	}
	if err := w.WriteAll(rows); err != nil {
		return err
	}
	w.Flush()
	return w.Error()
}

func f2(v float64) string { return fmt.Sprintf("%.2f", v) }
func f3(v float64) string { return fmt.Sprintf("%.3f", v) }

func writeBinsCSV(path string, bins []Bin) error {
	rows := make([][]string, 0, len(bins))
	for _, b := range bins {
		rows = append(rows, []string{
			fmt.Sprintf("%d", b.Index+1), f2(b.LoX), f2(b.HiX), f2(b.LoBytes), f2(b.HiBytes),
			fmt.Sprintf("%d", b.N), f3(b.HitRate), f2(b.Mean), f2(b.SD), f2(b.SE), f2(b.CI95Lo), f2(b.CI95Hi),
		})
	}
	return writeCSVPath(path, []string{"bucket", "loX_oct", "hiX_oct", "loBytes", "hiBytes", "n", "hitRate", "meanMs", "sdMs", "seMs", "ci95Lo", "ci95Hi"}, rows)
}

func writeHitSweepCSV(path string, rs []HitSweepRow) error {
	rows := make([][]string, 0, len(rs))
	for _, r := range rs {
		rows = append(rows, []string{f2(r.HitRate), fmt.Sprintf("%d", r.N), f2(r.MeanLatency), f2(r.SE), f2(r.StepDelta), f2(r.LawPred)})
	}
	return writeCSVPath(path, []string{"hitRate", "n", "meanMs", "seMs", "stepDeltaMs", "lawPredMs"}, rows)
}

func writeFamilyCSV(path string, rs []FamilyRow) error {
	rows := make([][]string, 0, len(rs))
	for _, r := range rs {
		rows = append(rows, []string{
			f2(r.G), fmt.Sprintf("%d", r.Seed), fmt.Sprintf("%d", r.N), fmt.Sprintf("%d", r.K),
			f2(r.BinSlope), f2(r.FirstMean), f2(r.LastMean), f2(r.LastMinusFirst),
			fmt.Sprintf("%d", r.MinBinIndex+1), fmt.Sprintf("%v", r.LastIsLowest), fmt.Sprintf("%v", r.Reversal),
			f2(r.BetaBase), f3(r.BetaSize), f2(r.BetaMiss), f3(r.DecompR2),
		})
	}
	return writeCSVPath(path, []string{"g", "seed", "n", "k", "binSlopeMsPerOct", "firstMean", "lastMean", "lastMinusFirst", "minMeanBucket", "lastIsLowest", "reversal", "betaBase", "betaSize", "betaMissOrigin", "r2"}, rows)
}

func writeKSweepCSV(path string, rs []KSweepRow) error {
	rows := make([][]string, 0, len(rs))
	for _, r := range rs {
		rows = append(rows, []string{
			fmt.Sprintf("%d", r.K), f2(r.WidthX), fmt.Sprintf("%d", r.NMin), f2(r.NMed), f2(r.PooledSD),
			f2(r.SEMedian), f2(r.SEContrast), f2(r.SignifThreshold), f2(r.PowerThreshold),
			f2(r.MedAdjContrast), f2(r.MaxAdjContrast),
			fmt.Sprintf("%v", r.NoiseMasked), f2(r.MissFraction), f2(r.ExactRho), f3(r.SignFlipRate), r.Verdict,
		})
	}
	return writeCSVPath(path, []string{"k", "widthOct", "minN", "medianN", "pooledSd", "medianSe", "contrastSe", "alphaThreshold", "powerThreshold", "medianTrueAdj", "maxTrueAdj", "masked", "rhoDesign", "rhoExactIntegrated", "signFlipMC", "verdict"}, rows)
}
