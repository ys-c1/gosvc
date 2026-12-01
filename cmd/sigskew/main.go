// sigskew 模拟带时间戳签名的偏移窗口校验：
// 在四组客户端时钟误差下统计拒签率，并与客户日志（慢 4 分钟事故）并列。
//
// 模型：客户端时钟偏移 k（k>0 快，k<0 慢），签名时间戳 t = 真实时刻 + k；
// 请求到达服务端的时延 d∈[0,dMax]；服务端观测偏移 Δ = d - k；
// 校验规则 |Δ| ≤ W（W 为偏移窗口），幂等表/签名有效期 T 用于重放防护。
package main

import (
	"fmt"
	"math"
	"math/rand"
)

const (
	N         = 200000          // 每组请求数
	threshold = 0.01            // 拒签率阈值 1%
	T         = 5 * 60.0        // 有效期（幂等 TTL / 签名有效期）5 分钟，秒
	dMean     = 0.3             // 网络+处理时延均值，秒
	dMax      = 2.0             // 时延上界，秒
	wCurrent  = 30.0            // 现网窗口 30 秒（"极小偏移"）
	wDerived  = 120.0           // 推导窗口 2 分钟，落在 [ε+dMax, T] 内（ε=1min 组）
)

// delay 生成截断指数时延。
func delay(r *rand.Rand) float64 {
	d := r.ExpFloat64() * dMean
	if d > dMax {
		d = dMax
	}
	return d
}

// rejectRate 返回时钟偏移 k（秒）、窗口 W（秒）下的拒签率。
func rejectRate(k, w float64, r *rand.Rand) float64 {
	rej := 0
	for i := 0; i < N; i++ {
		delta := delay(r) - k
		if math.Abs(delta) > w {
			rej++
		}
	}
	return float64(rej) / N
}

func main() {
	r := rand.New(rand.NewSource(20261202))

	groups := []struct {
		name string
		k    float64 // 客户端时钟偏移，秒；负=慢
	}{
		{"慢 10 分钟", -600},
		{"慢 1 分钟", -60},
		{"快 1 分钟", +60},
		{"快 10 分钟", +600},
	}

	fmt.Println("== 取值区间检验：W ∈ [ε+dMax, T]，T=300s ==")
	for _, eps := range []float64{60, 600} {
		lo := eps + dMax
		fmt.Printf("  误差 %4.0fs: 下界 ε+dMax = %5.1fs, 上界 T = %ds -> ", eps, lo, int(T))
		if lo <= T {
			fmt.Printf("区间非空 [%5.1f, %d]，可行（取 W=%ds）\n", lo, int(T), int(wDerived))
		} else {
			fmt.Printf("区间为空（%5.1f > %d），任何窗口都无法既放行又防重放\n", lo, int(T))
		}
	}
	fmt.Println()

	header := fmt.Sprintf("%-14s | %9s | %9s | %-8s | %s",
		"时钟误差", "拒签率@"+fmt.Sprint(int(wCurrent))+"s", "拒签率@"+fmt.Sprint(int(wDerived))+"s", "超阈值?", "误差超窗量 |k|-W")
	fmt.Println("== 四组时钟误差模拟（N=200000/组，阈值 1%）==")
	fmt.Println(header)
	for _, g := range groups {
		r1 := rejectRate(g.k, wCurrent, r)
		r2 := rejectRate(g.k, wDerived, r)
		over := ""
		if r1 > threshold {
			over = fmt.Sprintf("超 %+6.1fpp", (r1-threshold)*100)
		}
		fmt.Printf("%-14s | %12.4f%% | %12.4f%% | %-8s | %+.0fs\n",
			g.name, r1*100, r2*100, over, math.Abs(g.k)-wCurrent)
	}
	fmt.Println()

	// 客户日志：跨时区客户，客户端时钟慢 4 分钟，现网窗口 30s。
	// 仓库中没有真实日志，此行按事故描述以同一模型重建。
	kLog := -240.0
	rLog := rejectRate(kLog, wCurrent, r)
	fmt.Println("== 客户日志（按事故描述重建：慢 4 分钟，窗口 30s）==")
	fmt.Printf("  观测拒签率 %.4f%%（阈值 1%%，超 %+.1fpp）；误差超窗量 |k|-W = %+.0fs\n",
		rLog*100, (rLog-threshold)*100, math.Abs(kLog)-wCurrent)
	fmt.Printf("  判定：|k|=%ds > W=%ds，Δ=d-k≥%ds 恒大于 W，合法请求被全量判过期——与事故现象一致\n",
		int(math.Abs(kLog)), int(wCurrent), int(math.Abs(kLog)))
}
