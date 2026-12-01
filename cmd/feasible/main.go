// feasible 用解析模型计算 (分片数 N, 扫描周期 T) 的二维可行域。
//
// 时间单位统一为秒；预算常量集中在 const 区，取值依据见
// artifacts/analysis/constraints.md，端到端以题述基线
// （10000 键全表扫描 30ms）为锚点标定。
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"

	"gosvc/internal/toolpath"
)

const (
	K = 10000.0 // 稳态有效键数

	// —— 单条操作的真实成本锚点 ——
	alphaSec = 3e-6 // 每键全表扫描成本：30ms / 10000 = 3µs/键

	// —— 四条工程预算（SLO）——
	bScanSec = 0.005 // B1 单次桶扫描耗时上限：5ms（不超过 40ms 请求预算的 1/8）
	mu       = 0.05  // B2 分片元数据开销占有效条目内存比例上限：5%
	delta    = 0.10  // B3 过期条目残留占比上限：10%（TTL=60s → T ≤ 6s）
	sigma    = 0.006 // B4 写路径上扫描触发概率上限：0.6%（约每 167 次写摊一次扫描）

	ttlSec = 60.0 // 生产默认 TTL（api.DefaultOptions().IdemTTL）
)

type region struct {
	ReadFrac      float64 `json:"read_frac"`
	RWRatio       float64 `json:"rw_ratio"`       // p/(1-p)
	NMinScan      float64 `json:"n_min_scan"`     // B1 固定下界
	NMinFreq      float64 `json:"n_min_freq"`     // B4 在 T_max 处要求的 N 下界
	NLow          float64 `json:"n_low"`          // 两者取大
	NMaxMem       float64 `json:"n_max_mem"`      // B2
	TMinAtNScan   float64 `json:"t_min_at_nscan"` // B4 在 B1 下界处要求的 T
	TMaxSec       float64 `json:"t_max_sec"`      // B3
	Feasible      bool    `json:"feasible"`
	CriticalP     float64 `json:"critical_p"`
	CriticalRatio float64 `json:"critical_rw_ratio"`
	Note          string  `json:"note"`
}

func main() {
	outPath, err := toolpath.Artifact("analysis", "feasible.json")
	if err != nil {
		panic(err)
	}

	// 不依赖读写比的三条边界：
	nMin := K * alphaSec / bScanSec // B1: αK/N ≤ B
	nMaxMem := mu * K               // B2: N ≤ μK
	tMax := delta * ttlSec          // B3: T ≤ δ·TTL

	// 空域临界条件（B1 与 B4 矛盾）：
	//   B1 给 N ≥ N_min=αK/B；B4 在 N_min 处要求 T ≥ (1-p)/(σN_min)；
	//   B3 只给 T ≤ T_max。等号 (1-p)/(σN_min)=T_max 即临界：
	//   1-p_crit = σN_minT_max，r_crit = p_crit/(1-p_crit)。
	qCrit := sigma * nMin * tMax // 临界写占比 1-p
	pCrit := 1 - qCrit
	rCrit := pCrit / qCrit

	fracs := []float64{0.2, 0.4, 0.6, 0.8}
	regions := make([]region, 0, len(fracs))
	fmt.Printf("常量: K=%.0f α=%gs B=%gs μ=%.2f δ=%.2f σ=%.3f TTL=%.0fs\n",
		K, alphaSec, bScanSec, mu, delta, sigma, ttlSec)
	fmt.Printf("固定边界: N_min=%.1f  N_max(mem)=%.0f  T_max=%.1fs\n", nMin, nMaxMem, tMax)
	fmt.Printf("空域临界: 写占比 1-p ≤ %.3f，即读写比 ≥ %.2f:1（读占比 ≥ %.1f%%）才可行\n\n",
		qCrit, rCrit, pCrit*100)

	for _, p := range fracs {
		// B4: N ≥ (1-p)/(σT)，在 T=TMax 时取到最松的 N 下界。
		// 与 B1 合并后的 N 可行下界取两者较大值；N 的频率上界不存在，
		// 真正的上界只有 B2 的内存线。这里 nMaxFreq 记录 B4 在 T_max
		// 处要求的 N 下界，用来和 B1 对照谁在收口。
		nReqFreq := (1 - p) / (sigma * tMax)
		nLow := math.Max(nMin, nReqFreq)
		nMax := nMaxMem
		// 在 N=NMin(B1) 处 B4 要求的 T 下界。
		tMinAtNMin := (1 - p) / (sigma * nMin)

		r := region{
			ReadFrac:      p,
			RWRatio:       p / (1 - p),
			NMinScan:      nMin,
			NMinFreq:      nReqFreq,
			NLow:          nLow,
			NMaxMem:       nMax,
			TMinAtNScan:   tMinAtNMin,
			TMaxSec:       tMax,
			CriticalP:     pCrit,
			CriticalRatio: rCrit,
		}
		// 可行 iff B4 在 B1 的 N 下界处所要求的 T 下界不超过 B3 的 T 上界；
		// 内存线 N_min(B1) ≤ μK 同时成立。
		r.Feasible = tMinAtNMin <= tMax && nMin <= nMax
		switch {
		case !r.Feasible:
			r.Note = "可行域为空：B1 与 B4 互相矛盾，调 N/T 无解，需换数据结构"
		case nReqFreq > nMin:
			r.Note = "可行，N 下界由写路径扫描频率 B4 收口"
		default:
			r.Note = "可行，N 下界由单次扫描耗时 B1 收口"
		}
		regions = append(regions, r)

		if r.Feasible {
			fmt.Printf("读占比 %.0f%%（读写比 %4.2f:1）: N∈[%5.1f, %5.1f]（B1=%.1f, B4频率线=%.1f）  T∈[%.2fs, %.1fs]  feasible=true（%s）\n",
				p*100, r.RWRatio, nLow, nMax, nMin, nReqFreq, tMinAtNMin, tMax, r.Note)
		} else {
			fmt.Printf("读占比 %.0f%%（读写比 %4.2f:1）: 要求 T≥%.2fs 但 B3 只给 T≤%.1fs  feasible=false\n",
				p*100, r.RWRatio, tMinAtNMin, tMax)
			fmt.Printf("   矛盾量: T_min(N_min)-T_max = %+.2fs → %s\n",
				tMinAtNMin-tMax, r.Note)
		}
	}

	buf, _ := json.MarshalIndent(regions, "", "  ")
	if err := os.WriteFile(outPath, buf, 0o644); err != nil {
		panic(err)
	}
	fmt.Println("\n已写出", outPath)
}
