package obs

import (
	"fmt"
	"io"
	"time"
)

// Incident 复现事故里「应用日志 58s、网关日志 6m03s」的同一请求。
//
// 同一个请求的日志点按真实发生顺序铺开：网关接收 → 转发 → 应用接收
// → 应用开始 → 数据库开始/提交 → 应用结束 → 网关回包。应用侧时钟
// 比网关快 5m05s，于是：
//
//   - 应用侧同机相减：app.end_at - app.accept_at = 58s（真实且正确）
//   - 网关侧同机相减：gw.respond_at - gw.recv_at ≈ 58.7s
//   - 跨机相减：app.end_at - gw.recv_at ≈ 6m03s，多出的正是应用漂移
//
// 两个数其实都对，错的是把它们放在同一时钟轴上比较。
type Incident struct {
	TrueElapsed  time.Duration // 真实端到端耗时（网关视角）
	AppLocal     time.Duration // 应用本机时钟量的处理耗时
	GatewayLocal time.Duration // 网关本机时钟量的端到端耗时
	AppDrift     time.Duration // 应用侧时钟相对网关的漂移
	CrossDerived time.Duration // app.end_at - gw.recv_at，跨机相减
	GapError     time.Duration // CrossDerived - TrueElapsed
	Pairs        []Pair        // 该请求全部日志点，按真实发生顺序
}

// ReplicateIncident 构造事故复现数据。应用处理真实耗时 58s，应用侧
// 时钟漂移 5m05s，跨机相减恰好落在 6m03s 附近。
func ReplicateIncident() Incident {
	const appDrift = 5*time.Minute + 5*time.Second

	drifts := []Drift{
		{"gw-1", 0},
		{"app-1", appDrift},
		{"app-2", appDrift},
		{"db-1", 0},
	}
	// 数据库事件按真实时间夹在应用处理段内部，而不是排在它之后——
	// 后者会让 5m05s 漂移下数据库与网关的顺序也一起翻转，反而冲淡
	// 「应用侧整段被推迟」这一主症状。
	hops := []hop{
		{"gw.recv_at", "gw-1", 0},
		{"gw.forward_at", "gw-1", 50 * time.Millisecond},
		{"app.accept_at", "app-1", 300 * time.Millisecond},
		{"app.start_at", "app-1", 20 * time.Millisecond},
		{"db.begin_at", "db-1", 80 * time.Millisecond},
		{"db.commit_at", "db-1", 40 * time.Millisecond},
		// 应用处理 58s：app.end_at 与 app.accept_at 的真实间隔恰为 58s。
		{"app.end_at", "app-2", 58*time.Second - 140*time.Millisecond},
		{"gw.respond_at", "gw-1", 350 * time.Millisecond},
	}
	ps := make([]Pair, 0, len(hops))
	truth := base
	for _, h := range hops {
		truth = truth.Add(h.gap)
		ps = append(ps, Pair{
			Label: h.field, At: clockOf(h.machine, drifts).Stamp(truth),
			TrueAt: truth, Seq: len(ps), Machine: h.machine,
		})
	}
	byLabel := map[string]Pair{}
	for _, p := range ps {
		byLabel[p.Label] = p
	}
	appLocal := byLabel["app.end_at"].TrueAt.Sub(byLabel["app.accept_at"].TrueAt)
	gatewayLocal := byLabel["gw.respond_at"].At.Sub(byLabel["gw.recv_at"].At)
	cross := byLabel["app.end_at"].At.Sub(byLabel["gw.recv_at"].At) // 应用钟 - 网关钟
	trueElapsed := byLabel["gw.respond_at"].TrueAt.Sub(byLabel["gw.recv_at"].TrueAt)

	return Incident{
		TrueElapsed:  trueElapsed,
		AppLocal:     appLocal,
		GatewayLocal: gatewayLocal,
		AppDrift:     appDrift,
		CrossDerived: cross,
		GapError:     cross - trueElapsed,
		Pairs:        ps,
	}
}

// WriteIncidentReport 输出事故复现与两套时钟口径的对照。
func WriteIncidentReport(w io.Writer, in Incident) {
	fmt.Fprintln(w, "== 事故复现：同一请求，应用 58s、网关 6m03s ==")
	fmt.Fprintf(w, "网关真实端到端：    %v\n", in.TrueElapsed)
	fmt.Fprintf(w, "应用同机相减：      %v（app.end_at - app.accept_at）\n", in.AppLocal)
	fmt.Fprintf(w, "网关同机相减：      %v（gw.respond_at - gw.recv_at）\n", in.GatewayLocal)
	fmt.Fprintf(w, "跨机相减：          %v（app.end_at - gw.recv_at）\n", in.CrossDerived)
	fmt.Fprintf(w, "跨机口径误差：      %v（≈ 应用侧时钟漂移 %v）\n", in.GapError, in.AppDrift)
	fmt.Fprintf(w, "按真实时刻排序：    %v\n", SortedTrueLabels(in.Pairs))
	fmt.Fprintf(w, "按落地时间戳排序：  %v\n", SortedLabels(in.Pairs))
	fmt.Fprintln(w)
	fmt.Fprintln(w, "结论：58s 与 6m03s 不是两个耗时，而是两个时钟口径。应用与网关各自")
	fmt.Fprintln(w, "同机相减都得到 58s 左右；只有把 app.end_at 与 gw.recv_at 跨机相减，")
	fmt.Fprintln(w, "才多出应用侧那 5m05s 漂移。跨机时间戳未校时不能比较，先证明同一")
	fmt.Fprintln(w, "时钟源，再做顺序与耗时判断。")
}
