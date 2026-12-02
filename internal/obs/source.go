package obs

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// sourceHost 是一台机器相对外部时间源的晶振速率，单位为 ppm。
// 同一批机器的晶振彼此接近（相差几 ppm），自由运行时机器之间的
// 相对偏差很小；这正是「没有统一时钟源也勉强能排」的原因。
type sourceHost struct {
	machine string
	ppm     float64
}

var sourceHosts = []sourceHost{
	{"gw-1", 100},
	{"app-1", 98},
	{"app-2", 102},
	{"db-1", 100},
}

// SourceRow 是「外部时间源自上次成功同步后已过 H 小时」的一行证据。
type SourceRow struct {
	Hours       float64
	Drifts      []Drift
	Result      GroupResult
	MaxResidual time.Duration
}

// ppmToOffset 把 ppm 换算成 H 小时累计的漂移。
func ppmToOffset(ppm float64, hours float64) time.Duration {
	ns := ppm * 1e-6 * hours * float64(time.Hour)
	return time.Duration(ns)
}

// SourceTimeline 沿用同一串访问日志点，给出统一时钟源生命周期的三段证据：
//
//   - 刚同步（H=0）：偏移精确已知，校正后完全对齐，证明统一时钟源有效；
//   - 外部源整体不可用：各机按各自晶振自由运行。因为同一批机器晶振
//     只在几 ppm 内波动，机器之间只积累很小的相对偏差，错序有限；
//   - 外部源只对部分机器可用：拿到校正的机器被拉回参考时钟，连不上
//     的机器仍带着整段漂移，两类机器之间凭空多出一道完整漂移。错序
//     比整队自由运行更多——依赖外部源反而制造了更糟的状态。
func SourceTimeline() (healthy GroupResult, freeRun []SourceRow, partial []SourceRow) {
	// H=0：外部源可用，偏移精确已知，校正后对齐。
	zero := make([]Drift, 0, len(sourceHosts))
	offs := map[string]time.Duration{}
	for _, h := range sourceHosts {
		zero = append(zero, Drift{h.machine, 0})
		offs[h.machine] = 0
	}
	healthy = Analyze("外部源可用 H=0", Correct(drifted(base, zero), offs), zero)

	for _, hours := range []float64{1, 6, 24, 72} {
		drifts := make([]Drift, 0, len(sourceHosts))
		for _, h := range sourceHosts {
			drifts = append(drifts, Drift{h.machine, ppmToOffset(h.ppm, hours)})
		}
		ps := drifted(base, drifts)
		freeRun = append(freeRun, SourceRow{
			Hours:       hours,
			Drifts:      drifts,
			Result:      Analyze(fmt.Sprintf("自由运行 %.0fh", hours), ps, drifts),
			MaxResidual: maxPairResidual(drifts),
		})

		// 只有 gw-1/db-1 连得上外部源，offset 被校正；app-1/app-2 连不上，
		// 继续带着自己的漂移。校正后的机器与未校正的机器相差整段漂移。
		half := map[string]time.Duration{}
		for _, d := range drifts {
			if d.Machine == "gw-1" || d.Machine == "db-1" {
				half[d.Machine] = d.Offset
			}
		}
		partialRows := Analyze(fmt.Sprintf("半数校正 %.0fh", hours), Correct(ps, half), drifts)
		partial = append(partial, SourceRow{
			Hours:       hours,
			Drifts:      drifts,
			Result:      partialRows,
			MaxResidual: maxPairResidual(drifts), // 已校正侧残差 0，未校正侧满漂移
		})
	}
	return healthy, freeRun, partial
}

// maxPairResidual 返回任意两台机器之间残余偏差的最大值。排序只受
// 机器之间的相对偏差影响，同向的整体偏移可以整体扣掉。
func maxPairResidual(ds []Drift) time.Duration {
	var m time.Duration
	for i := range ds {
		for j := range ds {
			d := abs(ds[i].Offset - ds[j].Offset)
			if d > m {
				m = d
			}
		}
	}
	return m
}

// writeCols 按固定列宽输出一行。列宽按显示宽度算：中日韩字符占两格，
// 否则中文表头会和数字列错位。
func writeCols(w io.Writer, cols ...string) {
	const width = 20
	for _, c := range cols {
		pad := width - displayWidth(c)
		if pad < 0 {
			pad = 0
		}
		fmt.Fprint(w, c, strings.Repeat(" ", pad))
	}
	fmt.Fprintln(w)
}

func displayWidth(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x1100 && (r <= 0x115f || (r >= 0x2e80 && r <= 0xa4cf) ||
			(r >= 0xac00 && r <= 0xd7a3) || (r >= 0xf900 && r <= 0xfaff) ||
			(r >= 0xfe30 && r <= 0xfe4f) || (r >= 0xff00 && r <= 0xff60) ||
			(r >= 0xffe0 && r <= 0xffe6)) {
			n += 2
			continue
		}
		n++
	}
	return n
}

// WriteSourceReport 输出统一时钟源的生命周期证据。
func WriteSourceReport(w io.Writer, healthy GroupResult, freeRun, partial []SourceRow) {
	fmt.Fprintln(w, "== 统一时钟源：可用时对齐，不可用时不比自由运行好 ==")
	fmt.Fprintf(w, "外部源可用（H=0）：相邻错序 %d/%d，逆序对 %d/%d，最大机器间偏差 %v\n\n",
		healthy.Adjacent, healthy.AdjTotal, healthy.Inversions, healthy.PairTotal, healthy.MaxAbsError)
	writeCols(w, "自上次同步", "机器间偏差", "自由运行错序", "自由运行逆序", "部分可用错序", "部分可用逆序")
	for i := range freeRun {
		f, p := freeRun[i], partial[i]
		writeCols(w,
			fmt.Sprintf("%.0fh", f.Hours),
			fmt.Sprintf("%v", f.MaxResidual),
			fmt.Sprintf("%d/%d", f.Result.Adjacent, f.Result.AdjTotal),
			fmt.Sprintf("%d/%d", f.Result.Inversions, f.Result.PairTotal),
			fmt.Sprintf("%d/%d", p.Result.Adjacent, p.Result.AdjTotal),
			fmt.Sprintf("%d/%d", p.Result.Inversions, p.Result.PairTotal))
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "说明：H=0 时校正完全对齐。外部源整体不可用时，同批晶振只在几 ppm 内")
	fmt.Fprintln(w, "分化，机器间相对偏差增长慢，错序从 0/7 缓慢升到 2/7。更糟的是外部源")
	fmt.Fprintln(w, "只对部分机器可用：被校正的一侧与未校正的一侧之间多出一整段漂移，")
	fmt.Fprintln(w, "1h 就有 3 个逆序对，而同刻整队自由运行是 0 个；之后稳定在 9/28 的")
	fmt.Fprintln(w, "更高平台。依赖外部服务意味着它局部不可用的窗口比从未依赖它更糟。")
}
