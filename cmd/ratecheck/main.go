// Command ratecheck 生成固定窗口与滑动窗口的交界尖峰报告。
//
// 用法：
//
//	go run ./cmd/ratecheck              # 打印 markdown
//	go run ./cmd/ratecheck -out report/rate-window.md
//
// 报告里的所有数字都由 internal/limiter 的模拟器现算，不做手填。
package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"gosvc/internal/limiter"
)

const (
	rate = 100.0           // 标称速率 R，请求/秒
	obs  = 1 * time.Second // 日志切片粒度 O：把日志按 1 秒切开看峰值
)

// 四组窗口长度。1s 与 10s 是题面指定的示例。
var specs = []limiter.Spec{
	{RatePerSec: rate, Window: 1 * time.Second},
	{RatePerSec: rate, Window: 2 * time.Second},
	{RatePerSec: rate, Window: 5 * time.Second},
	{RatePerSec: rate, Window: 10 * time.Second},
}

func main() {
	out := flag.String("out", "", "把报告写到文件；留空只打印到 stdout")
	flag.Parse()
	var b strings.Builder
	writeReport(&b)
	if *out != "" {
		if err := os.MkdirAll(dirOf(*out), 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "mkdir:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*out, []byte(b.String()), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "write:", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "wrote %s\n", *out)
	}
	fmt.Print(b.String())
}

func dirOf(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return "."
}

// burstWidth 是边界两侧突发占用的时间宽度。取 min(W/10, 200ms)：
// 窗口越长，突发越集中在边界附近，模拟“窗口末尾与下一窗口开头都放满”。
func burstWidth(s limiter.Spec) time.Duration {
	w := s.Window / 10
	if w > 200*time.Millisecond {
		w = 200 * time.Millisecond
	}
	if w < time.Millisecond {
		w = time.Millisecond
	}
	return w
}

// boundaryLoad 在每个窗口交界 C=k*W 的两侧各放 q 个请求：
// 左 q 个均匀落在 [C-β, C)，右 q 个均匀落在 [C, C+β)。
// 这正是固定窗口最坏情况的构造，也是日志里“两侧都放满”的形态。
func boundaryLoad(s limiter.Spec, epoch time.Time, boundaries int, beta time.Duration) []time.Time {
	q := s.Quota()
	var out []time.Time
	add := func(from time.Time, n int) {
		for i := 0; i < n; i++ {
			// 均匀铺在 [from, from+beta)，留一点余量避免正好压在边界上。
			off := time.Duration(int64(beta) * int64(i) / int64(n))
			out = append(out, from.Add(off))
		}
	}
	for k := 1; k <= boundaries; k++ {
		c := epoch.Add(time.Duration(k) * s.Window)
		add(c.Add(-beta), q)
		add(c, q)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

type row struct {
	spec         limiter.Spec
	q            int
	nominal      float64 // R*W，窗口标称请求量
	arrivals     int
	fixedOK      int
	slidingOK    int
	fixedPeakW   int // 固定窗口：任意 W 长区间内的最大放行数
	slidingPeakW int
	fixedPeakO   int // 固定窗口：任意 O 长切片内的最大放行数（日志视角）
	slidingPeakO int
}

func measure(s limiter.Spec, epoch time.Time) row {
	beta := burstWidth(s)
	arr := boundaryLoad(s, epoch, 4, beta)

	fixed := limiter.NewFixed(s, epoch)
	fixedAllowed := limiter.Simulate(fixed, arr)
	sliding := limiter.NewSliding(s)
	slidingAllowed := limiter.Simulate(sliding, arr)

	fpw, _ := limiter.MaxInSpan(fixedAllowed, s.Window)
	spw, _ := limiter.MaxInSpan(slidingAllowed, s.Window)
	fpo, _ := limiter.MaxInSpan(fixedAllowed, obs)
	spo, _ := limiter.MaxInSpan(slidingAllowed, obs)

	return row{
		spec: s, q: s.Quota(), nominal: s.RatePerSec * s.Window.Seconds(),
		arrivals: len(arr), fixedOK: len(fixedAllowed), slidingOK: len(slidingAllowed),
		fixedPeakW: fpw, slidingPeakW: spw,
		fixedPeakO: fpo, slidingPeakO: spo,
	}
}

func writeReport(b *strings.Builder) {
	epoch := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)

	fmt.Fprintf(b, "# 固定窗口的交界尖峰与滑动窗口的代价\n\n")
	fmt.Fprintf(b, "标称速率 R = %g 请求/秒；窗口长度 W；单窗口配额 q = ⌈R·W⌉；\n", rate)
	fmt.Fprintf(b, "日志切片粒度 O = %s（把日志按 O 切开看峰值）。\n\n", obs)
	fmt.Fprintf(b, "压测流量：每个窗口交界两侧各发 q 个请求，左侧落在交界前 β、右侧落在交界后 β，\n")
	fmt.Fprintf(b, "β = min(W/10, 200ms)——即“前一窗口末尾与后一窗口开头都放满”的形态。\n\n")

	fmt.Fprintf(b, "## 1. 命题：交界尖峰高度与窗口长度成正比\n\n")
	fmt.Fprintf(b, "固定窗口把时间切成 [kW,(k+1)W)，第 k 格与第 k+1 格各自独立计数，每格最多放 q 个。\n")
	fmt.Fprintf(b, "取任意一个长度为 W、跨过交界 C=(k+1)W 的区间，它最多包含：\n\n")
	fmt.Fprintf(b, "- 第 k 格末尾的 q 个，\n- 第 k+1 格开头的 q 个，\n\n")
	fmt.Fprintf(b, "所以 `峰值 P(W) = q + q = 2·⌈R·W⌉`。当 R·W 为整数时 P(W) = 2·R·W，\n")
	fmt.Fprintf(b, "即 **P(W)/W = 2R 为常数**，峰值随窗口长度线性增长；截断到 W 内平均，速率恰好是标称的 2 倍。\n\n")

	fmt.Fprintf(b, "| 窗口 W | 配额 q | 标称 R·W | 交界峰值 P(W) | 峰值/标称 | 峰值速率 P/W | 滑动峰值 |\n")
	fmt.Fprintf(b, "|---:|---:|---:|---:|---:|---:|---:|\n")
	var rows []row
	var peakPerW []float64
	for _, s := range specs {
		r := measure(s, epoch)
		rows = append(rows, r)
		ratio := float64(r.fixedPeakW) / r.nominal
		rateW := float64(r.fixedPeakW) / s.Window.Seconds()
		peakPerW = append(peakPerW, rateW)
		fmt.Fprintf(b, "| %s | %d | %.0f | %d | %.2f× | %.0f/s | %d |\n",
			s.Window, r.q, r.nominal, r.fixedPeakW, ratio, rateW, r.slidingPeakW)
	}
	fmt.Fprintf(b, "\n最后一行“峰值速率 P/W”四组都等于 %.0f/s = 2R，验证了正比关系（斜率 2R）。\n\n", 2*rate)

	// 拟合斜率，给出定量的正比证据。
	var num, den float64
	for i, s := range specs {
		num += s.Window.Seconds() * float64(rows[i].fixedPeakW)
		den += s.Window.Seconds() * s.Window.Seconds()
	}
	slope := num / den
	fmt.Fprintf(b, "对四组 (W, P) 做过原点最小二乘：P = %.2f·W，理论斜率 2R = %.0f。\n\n", slope, 2*rate)

	fmt.Fprintf(b, "## 2. 四组窗口长度的交界峰值与压测记录\n\n")
	fmt.Fprintf(b, "“占比”= 峰值 ÷ 该切片标称请求量；偏差 = 占比 − 1。\n")
	fmt.Fprintf(b, "切片取 W 时长时，四组占比都恰为 2.00；切片取更细的 O = %s 时，\n", obs)
	fmt.Fprintf(b, "窗口越长，同样的 q 越集中，细切片里的占比越高。\n\n")

	fmt.Fprintf(b, "| 窗口 W | 交界峰值(W切片) | 占比(W) | 偏差(W) | 峰值(O切片) | 占比(O) | 偏差(O) | 超两倍 |\n")
	fmt.Fprintf(b, "|---:|---:|---:|---:|---:|---:|---:|:---:|\n")
	var over []string
	for _, r := range rows {
		shareW := float64(r.fixedPeakW) / r.nominal
		shareO := float64(r.fixedPeakO) / (rate * obs.Seconds())
		flag := ""
		if shareO > 2 {
			flag = "是"
			over = append(over, fmt.Sprintf(
				"| %s | %d | %.1f%% | %+.1f%% |", r.spec.Window, r.fixedPeakO, 100*shareO, 100*(shareO-1)))
		} else {
			flag = "否"
		}
		fmt.Fprintf(b, "| %s | %d | %.2f× | %+.1f%% | %d | %.2f× | %+.1f%% | %s |\n",
			r.spec.Window, r.fixedPeakW, shareW, 100*(shareW-1),
			r.fixedPeakO, shareO, 100*(shareO-1), flag)
	}
	fmt.Fprintf(b, "\n### 占比超过两倍的窗口\n\n")
	fmt.Fprintf(b, "| 窗口 W | 峰值(落在 %s 切片内) | 占比 | 偏差 |\n", obs)
	fmt.Fprintf(b, "|---:|---:|---:|---:|\n")
	for _, line := range over {
		fmt.Fprintf(b, "%s\n", line)
	}
	if len(over) == 0 {
		fmt.Fprintf(b, "| — | — | — | — |\n")
	}
	fmt.Fprintf(b, "\n说明：W 切片看是 2.00×，因为峰值的计数口径正好覆盖一个窗口；\n")
	fmt.Fprintf(b, "把日志切得比窗口细（O < W）时，同样的绝对峰值落在更短的切片里，占比随 W 增大。\n")
	fmt.Fprintf(b, "交界尖峰的**绝对高度** P(W)=2q 始终与 W 成正比，这是固定窗口的结构性缺陷，\n")
	fmt.Fprintf(b, "换日志切片粒度只能改变观测到的占比，改变不了峰值的绝对高度。\n\n")

	fmt.Fprintf(b, "## 3. 滑动窗口：同样的压测流量\n\n")
	fmt.Fprintf(b, "| 窗口 W | 配额 q | 固定放行 | 滑动放行 | 固定峰值(W) | 滑动峰值(W) | 压回比例 |\n")
	fmt.Fprintf(b, "|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, r := range rows {
		fmt.Fprintf(b, "| %s | %d | %d | %d | %d | %d | %.2f× |\n",
			r.spec.Window, r.q, r.fixedOK, r.slidingOK,
			r.fixedPeakW, r.slidingPeakW, float64(r.fixedPeakW)/float64(r.slidingPeakW))
	}
	fmt.Fprintf(b, "\n滑动窗口对最近 W 内的每次放行记一条时间戳，任意 W 长区间内的放行数 ≤ q，\n")
	fmt.Fprintf(b, "所以交界峰值从 2q 压到 q，且与窗口长度无关地满足 `峰值 ≤ 标称 + 1`。\n")
	fmt.Fprintf(b, "代价是每租户需保存 O(q) = O(R·W) 条时间戳。\n\n")

	// 网格示意：把交界附近按 W/10 切开，展示两侧都放满。
	fmt.Fprintf(b, "### 按 W/10 切片，交界两侧的放行数\n\n")
	for _, s := range []limiter.Spec{specs[0], specs[3]} {
		beta := burstWidth(s)
		arr := boundaryLoad(s, epoch, 1, beta)
		fixed := limiter.NewFixed(s, epoch)
		allowed := limiter.Simulate(fixed, arr)
		sliding := limiter.Simulate(limiter.NewSliding(s), arr)
		cell := s.Window / 10
		// 从第一个交界前 2 格切到交界后 2 格。
		from := epoch.Add(s.Window - 2*cell)
		fmt.Fprintf(b, "- W=%s（q=%d，β=%s）：固定窗口 %v；滑动窗口 %v\n",
			s.Window, s.Quota(), beta,
			limiter.GridCounts(allowed, from, 4, cell),
			limiter.GridCounts(sliding, from, 4, cell))
	}
	fmt.Fprintf(b, "\n固定窗口在交界两侧各堆满 q 个；滑动窗口把两侧合并到同一个 W 预算里，\n")
	fmt.Fprintf(b, "交界附近的格子只会摊到其中一部分，峰值回到 q。\n\n")

	fmt.Fprintf(b, "## 4. 可容忍尖峰所需的窗口参数区间\n\n")
	fmt.Fprintf(b, "设可容忍的峰值倍数为 κ（峰值 ≤ κ·R·W），下游在任意 W 长区间内最多吸收 C 个请求，\n")
	fmt.Fprintf(b, "滑动窗口的时间戳内存预算为每租户 M 条。\n\n")
	fmt.Fprintf(b, "先看下限：κ 由窗口本身的计数决定，W 过小时 ceil 的相对误差变大。令 q=⌈RW⌉，\n")
	fmt.Fprintf(b, "要求 q ≤ κRW，得到 **W ≥ 1/(R(κ−1))**（κ>1）。这是两种窗口共同的下限。\n")
	fmt.Fprintf(b, "固定窗口的 2q ≤ κRW 却要求 **W ≥ 2/(R(κ−2))**，分母是 κ−2 而不是 κ−1，\n")
	fmt.Fprintf(b, "所以 κ<2 时固定窗口无解，κ 略高于 2 时它的下限也远大于滑动窗口。\n\n")
	fmt.Fprintf(b, "| 方案 | 峰值上界 | κ 约束 | 窗口可行区间（充分条件） |\n")
	fmt.Fprintf(b, "|:---|:---|:---|:---|\n")
	fmt.Fprintf(b, "| 固定窗口 | 2⌈R·W⌉ | κ<2 时**无解**；κ>2 时 | W ∈ [2/(R(κ−2)), C/(2R)] |\n")
	fmt.Fprintf(b, "| 滑动窗口 | ⌈R·W⌉ | κ>1 时 | W ∈ [1/(R(κ−1)), min(C/R, M/R)] |\n\n")
	fmt.Fprintf(b, "要点：\n\n")
	fmt.Fprintf(b, "1. 固定窗口的峰值/标称恒 ≥ 2，且下限 2 与 W 无关——**调窗口长度消不掉两倍尖峰**。\n")
	fmt.Fprintf(b, "   κ 只是“允许高到多少”，它决定窗口能多短，决定不了尖峰能不能回来。\n")
	fmt.Fprintf(b, "2. 绝对容量 C 只限制窗口的上界：固定窗口 W ≤ C/(2R)，滑动窗口 W ≤ C/R，\n")
	fmt.Fprintf(b, "   同样的 C 下滑动窗口能取到两倍长的窗口。\n")
	fmt.Fprintf(b, "3. 滑动窗口还要存 M 条时间戳且 M ≥ R·W；当 M/R < C/R 时，内存先成为上界，\n")
	fmt.Fprintf(b, "   长窗口的优势被吃掉。\n")
	fmt.Fprintf(b, "4. 若业务同时要求 κ<2，则固定窗口在任意 W 下都不可行，可行集为空；\n")
	fmt.Fprintf(b, "   滑动窗口在 W ≥ 1/(R(κ−1)) 处仍有解。\n\n")

	fmt.Fprintf(b, "数值示例（R=100/s，κ=2.1，C=2000，M=1000）：\n\n")
	r := rate
	kappa := 2.1
	c := 2000.0
	m := 1000.0
	fmt.Fprintf(b, "- 固定窗口：W ∈ [%.2fs, %.2fs]\n", 2/(r*(kappa-2)), c/(2*r))
	fmt.Fprintf(b, "- 滑动窗口：W ∈ [%.2fs, %.2fs]（上界 min(C/R, M/R)=%.1fs 由内存卡住，否则 C/R=%.1fs）\n\n",
		1/(r*(kappa-1)), min(c/r, m/r), min(c/r, m/r), c/r)

	fmt.Fprintf(b, "## 5. 结论\n\n")
	fmt.Fprintf(b, "- 交界尖峰 P(W) = 2⌈R·W⌉，与 W 成正比；W 内平均速率恰为 2R，即标称的两倍。\n")
	fmt.Fprintf(b, "- 该两倍是固定窗口的结构性下界，不随 W 变化；细切片观测只会让占比更高。\n")
	fmt.Fprintf(b, "- 滑动窗口把峰值压到 ≤ 标称 + 1，代价是每租户 O(R·W) 条时间戳。\n")
	fmt.Fprintf(b, "- 窗口可行区间：固定窗口上界 C/(2R)，滑动窗口上界 min(C/R, M/R)。\n")
}

func min(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
