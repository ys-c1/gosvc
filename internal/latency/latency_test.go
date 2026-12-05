package latency

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// 固定种子下生成器必须逐次一致，保证报告/表格可复现。
func TestGenerateDeterministic(t *testing.T) {
	p := DefaultMain()
	a := Generate(p)
	b := Generate(p)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("同一 seed 的两次 Generate 结果不一致")
	}
	if len(a) != p.N {
		t.Fatalf("N=%d, got %d", p.N, len(a))
	}
}

func TestNormQuantileKnownValues(t *testing.T) {
	if got := NormQuantile(0.975); abs(got-1.9599639845) > 1e-6 {
		t.Fatalf("z_0.975 = %.6f", got)
	}
	if got := NormQuantile(0.80); abs(got-0.8416212336) > 1e-6 {
		t.Fatalf("z_0.80 = %.6f", got)
	}
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

// 主反例：8 个体大小桶中最大（体最大）桶的平均耗时必须最低，且差距显著。
func TestMainCounterexampleReversal(t *testing.T) {
	p := DefaultMain()
	rows := Generate(p)
	bins := Bucketize(rows, 8, p.RangeX())
	if len(bins) != 8 {
		t.Fatalf("bins=%d", len(bins))
	}
	last, first := bins[7].Mean, bins[0].Mean
	if !(last < first-20) {
		t.Fatalf("反转差距不足：first=%.2f last=%.2f gap=%.2f", first, last, first-last)
	}
	minIdx := 0
	for i, b := range bins {
		if b.Mean < bins[minIdx].Mean {
			minIdx = i
		}
	}
	if minIdx != 7 {
		t.Fatalf("均值最低桶是 #%d，期望最大桶 #8（固定种子下应稳定）", minIdx+1)
	}
	// 命中率必须沿体大小单调上升（混淆结构）。
	for i := 1; i < 8; i++ {
		if bins[i].HitRate <= bins[i-1].HitRate {
			t.Fatalf("命中率未单调上升：桶%d %.3f <= 桶%d %.3f", i+1, bins[i].HitRate, i, bins[i-1].HitRate)
		}
	}
}

// 多元分解必须从数据中恢复构造系数：体项≈1，回源≈T_o=80，截距≈Base=8。
func TestDecompositionRecoversMechanism(t *testing.T) {
	p := DefaultMain()
	rows := Generate(p)
	pred := make([][]float64, len(rows))
	y := make([]float64, len(rows))
	for i, q := range rows {
		pred[i] = []float64{p.SizeTerm(q.Size), q.Miss}
		y[i] = q.Latency
	}
	beta, r2 := OLSFit(pred, y)
	if beta == nil || len(beta) != 3 {
		t.Fatalf("OLS 失败: %v", beta)
	}
	if !(7 < beta[0] && beta[0] < 10) {
		t.Errorf("截距 Base 恢复异常: %.2f（期望≈8）", beta[0])
	}
	if !(0.9 < beta[1] && beta[1] < 1.1) {
		t.Errorf("体系数恢复异常: %.3f（期望≈1）", beta[1])
	}
	if !(76 < beta[2] && beta[2] < 84) {
		t.Errorf("回源系数恢复异常: %.2f（期望≈80）", beta[2])
	}
	if r2 < 0.9 {
		t.Errorf("R²=%.3f 过低", r2)
	}
}

// 命中率定律：扫描斜率≈−T_o，R²≈1，每个 0.1 档位增量为正且围绕 8ms。
func TestHitRateLawLinear(t *testing.T) {
	sw := hitRateSweep()
	if len(sw) != 7 {
		t.Fatalf("sweep rows=%d", len(sw))
	}
	hs := make([]float64, len(sw))
	ms := make([]float64, len(sw))
	var deltas []float64
	for i, r := range sw {
		hs[i] = r.HitRate
		ms[i] = r.MeanLatency
		if r.HitRate < 0.9 {
			deltas = append(deltas, r.StepDelta)
			if r.StepDelta <= 0 {
				t.Errorf("h=%.2f 档间增量非正: %.2f", r.HitRate, r.StepDelta)
			}
		}
	}
	slope, _, r2 := LinearFit(hs, ms)
	if !(slope < -72 && slope > -88) {
		t.Errorf("定律斜率=%.2f，期望≈-80", slope)
	}
	if r2 < 0.99 {
		t.Errorf("定律 R²=%.4f 过低", r2)
	}
	var sum float64
	for _, d := range deltas {
		sum += d
	}
	meanDelta := sum / float64(len(deltas))
	if !(6.5 < meanDelta && meanDelta < 9.5) {
		t.Errorf("平均档间增量=%.2f，期望≈8（0.1×T_o）", meanDelta)
	}
}

// 反例族：g=0 朴素桶序为“大=慢”，g=1 反转为“大=快”，但因果系数全程稳定。
func TestCounterexampleFamily(t *testing.T) {
	fam := counterexampleFamily()
	if len(fam) != 5 {
		t.Fatalf("family rows=%d", len(fam))
	}
	if fam[0].BinSlope <= 0.1 {
		t.Errorf("g=0 朴素斜率=%.2f，期望为正（无混淆时大体略慢）", fam[0].BinSlope)
	}
	if fam[4].BinSlope >= -3 {
		t.Errorf("g=1 朴素斜率=%.2f，期望显著为负", fam[4].BinSlope)
	}
	if !fam[2].Reversal || !fam[4].LastIsLowest {
		t.Errorf("中高混淆档应反转且最大桶最低: g=.5 reversal=%v, g=1 lastLowest=%v",
			fam[2].Reversal, fam[4].LastIsLowest)
	}
	for _, r := range fam {
		if !(77 < r.BetaMiss && r.BetaMiss < 83) {
			t.Errorf("g=%.2f 回源系数=%.2f 偏离构造值 80", r.G, r.BetaMiss)
		}
		if !(0.85 < r.BetaSize && r.BetaSize < 1.15) {
			t.Errorf("g=%.2f 体系数=%.3f 偏离 1", r.G, r.BetaSize)
		}
	}
}

// 区间公式：默认参数下非空，下界 9、上界约 34；且对 σ/δ 单调。
func TestBoundsIntervalAndMonotonicity(t *testing.T) {
	gran := DefaultGranular()
	sigma := PooledSD(Bucketize(Generate(gran), 16, gran.RangeX()))
	cfg := GranConfig{N: gran.N, Sigma: sigma, Delta: 6, Alpha: 0.05, Power: 0.80,
		FloorN: 30, RangeX: gran.RangeX(), FeatureWidth: 1, MissTol: 0.10}
	b := SolveBounds(cfg)
	if !b.NonEmpty {
		t.Fatalf("区间应为非空: [%d,%d]", b.FeasibleLo, b.FeasibleHi)
	}
	if b.KMinMiss != 9 {
		t.Errorf("K 下界=%d，期望 9", b.KMinMiss)
	}
	if !(30 <= b.KMax && b.KMax <= 40) {
		t.Errorf("K 上界=%d，期望约 34（σ=%.1f, n_min=%d）", b.KMax, sigma, b.NMinPower)
	}
	// δ 越小（要分辨更细对比）→ n_min 越大 → K 上界越小。
	smallDelta := cfg
	smallDelta.Delta = 3
	b2 := SolveBounds(smallDelta)
	if b2.KMax >= b.KMax {
		t.Errorf("δ 减半后 KMax=%d 应小于 %d", b2.KMax, b.KMax)
	}
	// σ 越大 → 所需样本越多 → K 上界越小。
	bigSigma := cfg
	bigSigma.Sigma = sigma * 2
	b3 := SolveBounds(bigSigma)
	if b3.KMax >= b.KMax {
		t.Errorf("σ 加倍后 KMax=%d 应小于 %d", b3.KMax, b.KMax)
	}
	// ε 越宽容（允许更多漏判）→ 下界越小。
	looseEps := cfg
	looseEps.MissTol = 0.5
	b4 := SolveBounds(looseEps)
	if b4.KMinMiss >= b.KMinMiss {
		t.Errorf("ε=0.5 时 K 下界=%d 应小于 %d", b4.KMinMiss, b.KMinMiss)
	}
}

// 矩形探针的精确积分稀释应与闭式 ρ 在扫描网格上一致：K=4→0.6，K=8→0.2，K=16→0。
func TestMissFractionIntegration(t *testing.T) {
	f := Feature{Center: 8, Width: 1, Amp: 6, Shape: FeatureRect}
	cases := map[int]float64{4: 0.60, 8: 0.20, 16: 0.0, 32: 0.0}
	for k, want := range cases {
		got := exactMissRho(f, k, 10)
		if abs(got-want) > 0.02 {
			t.Errorf("K=%d exactRho=%.3f，期望≈%.2f", k, got, want)
		}
		design := mathMax(0, 1-1.0*float64(k)/10)
		if abs(design-got) > 0.02 {
			t.Errorf("K=%d 闭式 ρ=%.3f 与积分 %.3f 不一致", k, design, got)
		}
	}
}

func mathMax(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// 细桶的相邻符号翻转率必须显著高于中桶（噪声掩盖真实差异的经验证据）。
func TestSignFlipIncreasesWithFineness(t *testing.T) {
	a := Pipeline(20)
	if len(a.KSweep) != 7 {
		t.Fatalf("KSweep rows=%d", len(a.KSweep))
	}
	r16 := kRow(a.KSweep, 16)
	r256 := kRow(a.KSweep, 256)
	if !(r256.SignFlipRate > 0.30) {
		t.Errorf("K=256 符号翻转率=%.2f，期望>0.30", r256.SignFlipRate)
	}
	if !(r16.SignFlipRate < 0.20) {
		t.Errorf("K=16 符号翻转率=%.2f，期望<0.20", r16.SignFlipRate)
	}
	if r256.SignFlipRate <= r16.SignFlipRate {
		t.Errorf("翻转率未随细分上升: K16=%.2f K256=%.2f", r16.SignFlipRate, r256.SignFlipRate)
	}
	// 每桶 SE 必须随 K 增大（n 下降）。
	r4 := kRow(a.KSweep, 4)
	if !(r256.SEMedian > 3*r4.SEMedian) {
		t.Errorf("SE 未随 K 显著上升: K4=%.2f K256=%.2f", r4.SEMedian, r256.SEMedian)
	}
}

// 端到端：流水线能写出全部产物，JSON 可回读，报告包含区间与关键结论。
func TestPipelineWritesArtifacts(t *testing.T) {
	a := Pipeline(8)
	dir := t.TempDir()
	if err := a.WriteArtifacts(dir); err != nil {
		t.Fatalf("WriteArtifacts: %v", err)
	}
	want := []string{
		"bucket-report.md", "bucket-tables.json",
		"size-buckets-main.csv", "hitrate-sweep.csv",
		"counterexample-family.csv", "granularity-sweep.csv",
	}
	for _, name := range want {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err != nil {
			t.Errorf("产物缺失 %s: %v", name, err)
		}
	}
	rep, err := os.ReadFile(filepath.Join(dir, "bucket-report.md"))
	if err != nil {
		t.Fatal(err)
	}
	rs := string(rep)
	for _, sub := range []string{"可行区间", "K ∈ [9, 34]", "命中率", "反例族", "漏判", "符号翻转"} {
		if !strings.Contains(rs, sub) {
			t.Errorf("报告缺少关键内容: %q", sub)
		}
	}
	jb, err := os.ReadFile(filepath.Join(dir, "bucket-tables.json"))
	if err != nil {
		t.Fatal(err)
	}
	var back Analysis
	if err := json.Unmarshal(jb, &back); err != nil {
		t.Fatalf("JSON 回读失败: %v", err)
	}
	if back.Bounds.FeasibleHi != 34 || !back.Bounds.NonEmpty {
		t.Errorf("回读区间异常: %+v", back.Bounds)
	}
	if len(back.MainBins) != 8 || len(back.HitSweep) != 7 || len(back.Family) != 5 || len(back.KSweep) != 7 {
		t.Errorf("回读表行数异常: bins=%d sweep=%d family=%d ksweep=%d",
			len(back.MainBins), len(back.HitSweep), len(back.Family), len(back.KSweep))
	}
	if console := a.Console(); !strings.Contains(console, "可行区间") {
		t.Error("Console 摘要缺少区间")
	}
}

// 非法桶数必须 panic，避免静默错误。
func TestBucketizeRejectsZeroK(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Bucketize(k=0) 应 panic")
		}
	}()
	Bucketize(Generate(DefaultMain()), 0, 10)
}
