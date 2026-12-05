// Package latency 用可复现的合成请求日志，检验“慢请求=大请求”这一直觉，
// 并把真正的驱动（缓存命中/回源）写成可证明的线性模型，最后给出分桶粒度的可行区间。
//
// 所有数字都由本包代码现算：cmd/bucketlab 跑完整流水线并把表格写成
// artifacts/bucket-report.md 与 artifacts/bucket-tables.json，测试断言关键不变量。
package latency

import (
	"math"
	"math/rand"
)

// 单位约定：耗时一律毫秒（ms）；请求体大小一律字节（B）；带宽一律字节/毫秒
// （64 MB/s = 64_000 B/ms，128 MB/s = 128_000 B/ms）。

// Request 是一条请求日志记录。
type Request struct {
	ID      int     `json:"id"`
	Size    float64 `json:"sizeBytes"` // 请求体（线上字节）
	X       float64 `json:"x"`         // log2(Size/SizeMin)，落在 [0, RangeX]
	Hit     bool    `json:"hit"`       // 是否缓存命中
	Miss    float64 `json:"miss"`      // 未命中指示量（0/1）
	HitProb float64 `json:"hitProb"`   // 生成时该 X 对应的命中概率（潜变量）
	Origin  float64 `json:"originMs"`  // 本次未命中实际回源耗时；命中为 0
	Latency float64 `json:"latencyMs"` // 观测端到端耗时
}

// Feature 是注入到曲线上的局部差异探针，用来量化“桶太粗会把真实局部差异稀释成漏判”。
// Shape="rect" 为宽度内恒定增幅的矩形差异带；Shape="tri"（默认）为三角形凸起。
type Feature struct {
	Center float64 `json:"centerX"` // 中心 X 坐标
	Width  float64 `json:"widthX"`  // 支撑全宽（X 单位，即八度数）
	Amp    float64 `json:"ampMs"`   // 峰值增幅 ms
	Shape  string  `json:"shape"`   // "rect" 或 "tri"
}

const (
	FeatureRect = "rect"
	FeatureTri  = "tri"
)

// Add 返回探针在 x 处给耗时增加的毫秒数。
func (f Feature) Add(x float64) float64 {
	if f.Width <= 0 || f.Amp == 0 {
		return 0
	}
	d := math.Abs(x - f.Center)
	half := f.Width / 2
	if d >= half {
		return 0
	}
	if f.Shape == FeatureRect {
		return f.Amp // 矩形差异带：带内恒定
	}
	return f.Amp * (1 - d/half) // 默认三角形
}

// GenParams 是反例族数据生成过程的参数。
type GenParams struct {
	N         int      // 样本数
	Seed      int64    // 随机种子（固定种子 => 结果可复现）
	SizeMin   float64  // 最小请求体字节，默认 1 KiB
	SizeMax   float64  // 最大请求体字节，默认 1 MiB
	H0        float64  // X=0（最小体）处的命中率
	H1        float64  // X=RangeX（最大体）处的命中率
	Gradient  float64  // 混淆强度 g∈[0,1]：命中率沿 X 从 H0 线性插值到 H1
	BaseMS    float64  // 与体大小、缓存无关的基础耗时
	Bandwidth float64  // 有效传输带宽 B/ms
	OriginMS  float64  // 回源跳平均耗时 T_o（与体大小无关）
	OriginSD  float64  // 回源耗时抖动
	NoiseSD   float64  // 其余观测噪声标准差
	Feature   *Feature // 可选局部探针
}

// RangeX 返回体大小跨的八度数：log2(SizeMax/SizeMin)。
func (p GenParams) RangeX() float64 { return math.Log2(p.SizeMax / p.SizeMin) }

// HitProbAt 返回 x 处的缓存命中概率：h(x)=H0+g·(H1−H0)·x/R。
func (p GenParams) HitProbAt(x float64) float64 {
	r := p.RangeX()
	h := p.H0 + p.Gradient*(p.H1-p.H0)*clamp01(x/r)
	return clamp01(h)
}

// SizeAt 把 X 坐标换回字节数：S=SizeMin·2^X。
func (p GenParams) SizeAt(x float64) float64 { return p.SizeMin * math.Pow(2, x) }

// SizeTerm 返回体传输项 S/W（ms）。
func (p GenParams) SizeTerm(size float64) float64 { return size / p.Bandwidth }

// MeanCurve 是给定 X 处的条件期望耗时（不含随机噪声）：
// E[L|x] = Base + S(x)/W + (1−h(x))·T_o + Feature(x)。
// 这正是“平均耗时 = 基础项 + 未命中率 × 回源耗时 + 体传输项”的乘积模型。
func (p GenParams) MeanCurve(x float64) float64 {
	h := p.HitProbAt(x)
	mu := p.BaseMS + p.SizeTerm(p.SizeAt(x)) + (1-h)*p.OriginMS
	if p.Feature != nil {
		mu += p.Feature.Add(x)
	}
	return mu
}

// DefaultMain 返回主反例参数：大体请求反而命中率高（强混淆），
// 回源跳 80ms 且与体大小无关，体传输项在 1MiB 上也只有约 8ms。
func DefaultMain() GenParams {
	return GenParams{
		N: 20000, Seed: 20261206,
		SizeMin: 1024, SizeMax: 1 << 20,
		H0: 0.30, H1: 0.97, Gradient: 1,
		BaseMS: 8, Bandwidth: 128000, // 128 MB/s
		OriginMS: 80, OriginSD: 12, NoiseSD: 6,
	}
}

// DefaultGranular 返回粒度对照用的采样窗口参数（与主数据同机制、同 N，
// 即一个完整生产窗口；种子独立以便符号翻转蒙特卡洛逐重复变化）。
func DefaultGranular() GenParams {
	p := DefaultMain()
	p.N = 20000
	p.Seed = 20261207
	return p
}

// DefaultProbe 返回漏判稀释核算用的平坦基线探针参数：命中率恒定 0.6、
// 带宽极大（消去体传输趋势），在 X=8（约 256 KiB）处放宽 1 个八度、
// 高 6ms 的矩形差异带。
func DefaultProbe(seed int64) GenParams {
	return GenParams{
		N: 2000, Seed: seed,
		SizeMin: 1024, SizeMax: 1 << 20,
		H0: 0.60, H1: 0.60, Gradient: 1,
		BaseMS: 8, Bandwidth: 1e9,
		OriginMS: 80, OriginSD: 12, NoiseSD: 6,
		Feature: &Feature{Center: 8, Width: 1.0, Amp: 6, Shape: FeatureRect},
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// gauss 用 Box–Muller 从标准正态抽样。
func gauss(r *rand.Rand) float64 {
	u := 1 - r.Float64() // 避免 log(0)
	v := r.Float64()
	return math.Sqrt(-2*math.Log(u)) * math.Cos(2*math.Pi*v)
}

// Generate 按参数生成一组请求日志；固定 Seed 时逐次运行完全一致。
func Generate(p GenParams) []Request {
	r := rand.New(rand.NewSource(p.Seed))
	R := p.RangeX()
	rows := make([]Request, p.N)
	for i := 0; i < p.N; i++ {
		x := r.Float64() * R
		size := p.SizeAt(x)
		h := p.HitProbAt(x)
		hit := r.Float64() < h
		var origin float64
		miss := 0.0
		if !hit {
			miss = 1
			origin = math.Max(10, p.OriginMS+gauss(r)*p.OriginSD)
		}
		lat := p.BaseMS + p.SizeTerm(size) + origin + gauss(r)*p.NoiseSD
		if p.Feature != nil {
			lat += p.Feature.Add(x)
		}
		rows[i] = Request{
			ID: i + 1, Size: size, X: x, Hit: hit, Miss: miss,
			HitProb: h, Origin: origin, Latency: lat,
		}
	}
	return rows
}

// Bin 是一个按 X=log2(体大小) 等宽切出的桶及其统计量。
type Bin struct {
	Index    int     `json:"index"`
	LoX      float64 `json:"loX"`
	HiX      float64 `json:"hiX"`
	CenterX  float64 `json:"centerX"`
	LoBytes  float64 `json:"loBytes"`
	HiBytes  float64 `json:"hiBytes"`
	N        int     `json:"n"`
	MinN     int     `json:"-"`
	MeanSize float64 `json:"meanSizeBytes"`
	HitRate  float64 `json:"hitRate"`
	Mean     float64 `json:"meanMs"`
	SD       float64 `json:"sdMs"`
	SE       float64 `json:"seMs"`
	CI95Lo   float64 `json:"ci95LoMs"`
	CI95Hi   float64 `json:"ci95HiMs"`
}

// Bucketize 把请求按 X 等宽切成 k 个桶并计算均值/标准差/标准误/95% 置信区间。
// xRange 为 X 值域长度（通常是 RangeX()=10）。
func Bucketize(rows []Request, k int, xRange float64) []Bin {
	if k <= 0 {
		panic("latency: bucket count must be positive")
	}
	w := xRange / float64(k)
	bins := make([]Bin, k)
	for i := range bins {
		lo := float64(i) * w
		hi := lo + w
		bins[i] = Bin{Index: i, LoX: lo, HiX: hi, CenterX: (lo + hi) / 2,
			LoBytes: 1024 * math.Pow(2, lo), HiBytes: 1024 * math.Pow(2, hi)}
	}
	sums := make([]struct {
		n, hits         int
		size, lat, lat2 float64
	}, k)
	for _, q := range rows {
		idx := int(q.X / w)
		if idx >= k {
			idx = k - 1 // X==xRange 落在最后一个桶的上边界
		}
		if idx < 0 {
			idx = 0
		}
		s := &sums[idx]
		s.n++
		if q.Hit {
			s.hits++
		}
		s.size += q.Size
		s.lat += q.Latency
		s.lat2 += q.Latency * q.Latency
	}
	for i := range bins {
		s := sums[i]
		b := &bins[i]
		b.N = s.n
		if s.n == 0 {
			continue
		}
		b.MeanSize = s.size / float64(s.n)
		b.HitRate = float64(s.hits) / float64(s.n)
		b.Mean = s.lat / float64(s.n)
		if s.n > 1 {
			// 样本方差（n-1）
			v := (s.lat2 - s.lat*s.lat/float64(s.n)) / float64(s.n-1)
			if v > 0 {
				b.SD = math.Sqrt(v)
			}
			b.SE = b.SD / math.Sqrt(float64(s.n))
			b.CI95Lo = b.Mean - 1.96*b.SE
			b.CI95Hi = b.Mean + 1.96*b.SE
		}
	}
	return bins
}

// PooledSD 计算各桶内合并标准差（按 n-1 加权的残差离散度）。
func PooledSD(bins []Bin) float64 {
	var ss, df float64
	for _, b := range bins {
		if b.N > 1 {
			ss += b.SD * b.SD * float64(b.N-1)
			df += float64(b.N - 1)
		}
	}
	if df == 0 {
		return 0
	}
	return math.Sqrt(ss / df)
}

// MinBinN 返回最少样本桶的样本量。
func MinBinN(bins []Bin) int {
	m := 0
	for _, b := range bins {
		if m == 0 || b.N < m {
			m = b.N
		}
	}
	return m
}

// MeanBinN 返回平均每桶样本量。
func MeanBinN(bins []Bin) float64 {
	total := 0
	for _, b := range bins {
		total += b.N
	}
	return float64(total) / float64(len(bins))
}

// LinearFit 做一元最小二乘 y=a+b·x，返回斜率、截距与 R²。
func LinearFit(xs, ys []float64) (slope, intercept, r2 float64) {
	n := float64(len(xs))
	if n < 2 || len(ys) != len(xs) {
		return 0, 0, 0
	}
	var sx, sy, sxx, sxy float64
	for i := range xs {
		sx += xs[i]
		sy += ys[i]
		sxx += xs[i] * xs[i]
		sxy += xs[i] * ys[i]
	}
	den := n*sxx - sx*sx
	if math.Abs(den) < 1e-12 {
		return 0, sy / n, 0
	}
	slope = (n*sxy - sx*sy) / den
	intercept = (sy - slope*sx) / n
	var ssRes, ssTot float64
	my := sy / n
	for i := range ys {
		pred := intercept + slope*xs[i]
		ssRes += (ys[i] - pred) * (ys[i] - pred)
		ssTot += (ys[i] - my) * (ys[i] - my)
	}
	if ssTot > 0 {
		r2 = 1 - ssRes/ssTot
	}
	return
}

// OLSFit 做带截距的多元最小二乘：y = beta[0] + beta[1]*x1 + ...。
// 输入行的第一列约定为自变量（不含截距），函数内部补 1。返回系数与 R²。
func OLSFit(rows [][]float64, y []float64) (beta []float64, r2 float64) {
	n := len(rows)
	if n == 0 || len(y) != n {
		return nil, 0
	}
	p := len(rows[0]) + 1
	// 构造 X'X 与 X'y
	xtx := make([][]float64, p)
	xty := make([]float64, p)
	for i := range xtx {
		xtx[i] = make([]float64, p)
	}
	for i := 0; i < n; i++ {
		x := make([]float64, p)
		x[0] = 1
		copy(x[1:], rows[i])
		for a := 0; a < p; a++ {
			xty[a] += x[a] * y[i]
			for b := 0; b < p; b++ {
				xtx[a][b] += x[a] * x[b]
			}
		}
	}
	beta = gaussianSolve(xtx, xty)
	if beta == nil {
		return nil, 0
	}
	var ssRes, ssTot, sy float64
	for _, v := range y {
		sy += v
	}
	my := sy / float64(n)
	for i := 0; i < n; i++ {
		pred := beta[0]
		for j := 0; j < len(rows[i]); j++ {
			pred += beta[j+1] * rows[i][j]
		}
		d := y[i] - pred
		ssRes += d * d
		d = y[i] - my
		ssTot += d * d
	}
	if ssTot > 0 {
		r2 = 1 - ssRes/ssTot
	}
	return beta, r2
}

// gaussianSolve 用带部分主元的高斯消元解 A·x=b；奇异时返回 nil。
func gaussianSolve(a [][]float64, b []float64) []float64 {
	n := len(b)
	m := make([][]float64, n)
	for i := 0; i < n; i++ {
		m[i] = append(append([]float64{}, a[i]...), b[i])
	}
	for col := 0; col < n; col++ {
		pivot := col
		best := math.Abs(m[col][col])
		for r := col + 1; r < n; r++ {
			if v := math.Abs(m[r][col]); v > best {
				best = v
				pivot = r
			}
		}
		if best < 1e-12 {
			return nil
		}
		m[col], m[pivot] = m[pivot], m[col]
		for r := 0; r < n; r++ {
			if r == col {
				continue
			}
			factor := m[r][col] / m[col][col]
			for c := col; c <= n; c++ {
				m[r][c] -= factor * m[col][c]
			}
		}
	}
	x := make([]float64, n)
	for i := 0; i < n; i++ {
		x[i] = m[i][n] / m[i][i]
	}
	return x
}

// NormQuantile 返回标准正态分位数（Peter Acklam 有理近似，误差约 1e-9）。
func NormQuantile(p float64) float64 {
	if p <= 0 || p >= 1 {
		return math.NaN()
	}
	a := []float64{-3.969683028665376e+01, 2.209460984245205e+02, -2.759285104469687e+02,
		1.383577518672690e+02, -3.066479806614716e+01, 2.506628277459239e+00}
	b := []float64{-5.447609879822406e+01, 1.615858368580409e+02, -1.556989798598866e+02,
		6.680131188771972e+01, -1.328068155288572e+01}
	c := []float64{-7.784894002430293e-03, -3.223964580411365e-01, -2.400758277161838e+00,
		-2.549732539343734e+00, 4.374664141464968e+00, 2.938163982698783e+00}
	d := []float64{7.784695709041462e-03, 3.224671290700398e-01, 2.445134137142996e+00,
		3.754408661907416e+00}
	const plow = 0.02425
	const phigh = 1 - plow
	if p < plow {
		q := math.Sqrt(-2 * math.Log(p))
		return (((((c[0]*q+c[1])*q+c[2])*q+c[3])*q+c[4])*q + c[5]) /
			((((d[0]*q+d[1])*q+d[2])*q+d[3])*q + 1)
	}
	if p <= phigh {
		q := p - 0.5
		r := q * q
		return (((((a[0]*r+a[1])*r+a[2])*r+a[3])*r+a[4])*r + a[5]) * q /
			(((((b[0]*r+b[1])*r+b[2])*r+b[3])*r+b[4])*r + 1)
	}
	q := math.Sqrt(-2 * math.Log(1-p))
	return -(((((c[0]*q+c[1])*q+c[2])*q+c[3])*q+c[4])*q + c[5]) /
		((((d[0]*q+d[1])*q+d[2])*q+d[3])*q + 1)
}
