package obs

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// DriftGroups 是四组漂移量。第一组模拟「时钟基本同步，但有一台
// 服务器慢了两秒」；第三、四组是事故里应用侧慢几分钟的情形。
func DriftGroups() []struct {
	Name   string
	Drifts []Drift
} {
	return []struct {
		Name   string
		Drifts []Drift
	}{
		{"G1 两台轻微漂移", []Drift{
			{"gw-1", 0}, {"app-1", 2 * time.Second}, {"app-2", 0}, {"db-1", -500 * time.Millisecond},
		}},
		{"G2 四台全部偏移", []Drift{
			{"gw-1", time.Second}, {"app-1", -2 * time.Second}, {"app-2", 2 * time.Second}, {"db-1", -time.Second},
		}},
		{"G3 应用侧慢五分钟", []Drift{
			{"gw-1", 0}, {"app-1", 5 * time.Minute}, {"app-2", 5 * time.Minute}, {"db-1", 0},
		}},
		{"G4 极端漂移", []Drift{
			{"gw-1", -3 * time.Minute}, {"app-1", 5 * time.Minute}, {"app-2", 4 * time.Minute}, {"db-1", -5 * time.Minute},
		}},
	}
}

// AnalyzeAll 跑四组漂移量，并附上同源基线与统一时钟源校正后的结果。
func AnalyzeAll() (baseline GroupResult, groups []GroupResult, corrected []GroupResult) {
	baseline = Analyze("G0 同源基线", sameSource(base), nil)
	for _, g := range DriftGroups() {
		ps := drifted(base, g.Drifts)
		groups = append(groups, Analyze(g.Name, ps, g.Drifts))
		off := map[string]time.Duration{}
		for _, d := range g.Drifts {
			off[d.Machine] = d.Offset
		}
		corrected = append(corrected, Analyze(g.Name+"（同一时钟源校正后）", Correct(ps, off), nil))
	}
	return baseline, groups, corrected
}

// WriteReport 输出人类可读的比对报告。
func WriteReport(w io.Writer, baseline GroupResult, groups, corrected []GroupResult) {
	fmt.Fprintln(w, "== 前提：跨机比较时间戳要求同一时钟源 ==")
	fmt.Fprintf(w, "同源基线：相邻错序 %d/%d，逆序对 %d/%d（%.1f%%），最大误差 %v，跨度 %v\n\n",
		baseline.Adjacent, baseline.AdjTotal, baseline.Inversions, baseline.PairTotal,
		100*baseline.InversionPct, baseline.MaxAbsError, baseline.Span)

	fmt.Fprintln(w, "== 不同源：漂移导致排序失效 ==")
	writeCols(w, "组", "相邻错序", "逆序对", "最大误差", "误差/跨度")
	for _, g := range groups {
		writeCols(w,
			g.Name,
			fmt.Sprintf("%d/%d", g.Adjacent, g.AdjTotal),
			fmt.Sprintf("%d/%d (%.1f%%)", g.Inversions, g.PairTotal, 100*g.InversionPct),
			g.MaxAbsError.String(),
			fmt.Sprintf("%.1f%%", 100*g.ErrorShare))
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "按落地时间戳的实际顺序：")
	for _, g := range groups {
		fmt.Fprintf(w, "  %-18s %s\n", g.Name, strings.Join(SortedLabels(g.Pairs), " "))
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "== 统一时钟源：用已知偏移回算后可对齐 ==")
	for _, c := range corrected {
		fmt.Fprintf(w, "%-34s 相邻错序 %d/%d，逆序对 %d，最大残余误差 %v\n",
			c.Name, c.Adjacent, c.AdjTotal, c.Inversions, c.MaxAbsError)
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "== 错序明细：漂移、字段与占比偏差 ==")
	fmt.Fprintf(w, "%-22s %-14s %-14s %10s %10s %10s %10s %8s\n",
		"组", "前一条字段", "后一条字段", "前条漂移", "后条漂移", "真实间隔", "观测间隔", "间隔偏差")
	for _, g := range groups {
		for _, b := range g.Bad {
			fmt.Fprintf(w, "%-22s %-14s %-14s %+10v %+10v %10v %10v %7.1f%%\n",
				g.Name, b.Prev.Label, b.Next.Label, b.PrevDrift, b.NextDrift,
				b.TrueGap, b.ObservedGap, 100*b.GapError)
		}
	}
}
