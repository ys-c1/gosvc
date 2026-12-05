// Package main 是灰度标签透传仿真器。
//
// 它把一条调用链抽象成 B 个跨进程出口（egress）：网关按目标比例 p 给灰度请求
// 打标签，标签逐跳向下游传递；认识标签的中间件原样透传，不认识的中间件在该跳
// 剥掉标签，下游失去标签后只能走缺省（稳定版）路由。每个出口的入站标签状态与
// 实际路由结果写成网关日志，再由 aggregate 从日志聚合，供与模型预测对账。
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// targetCanary 是网关上配置的灰度目标比例 p = 50%。
const targetCanary = 0.5

// Egress 是一次跨进程调用的出口，也就是标签透传的一个边界。
type Egress struct {
	Name  string // 全局唯一的出口名
	Kind  string // 中间件类型
	Aware bool // 该中间件是否识别并透传灰度标签
}

// Route 是一条调用链路由，Hops 等于链路上的跨进程出口数 B。
type Route struct {
	Group    string
	Volume   int // 该路由在统计窗口内的请求数
	Egresses []Egress
}

// Record 是网关在某个出口观测到的一条日志。
type Record struct {
	Scenario     string
	Group        string
	ReqID        int
	EgressIndex  int // 1 起算
	EgressName   string
	LabelPresent bool // 入站请求是否携带灰度标签
	RoutedCanary bool // 该跳是否被路由到灰度版本
}

// scenario 定义一组中间件升级状态。
type scenario struct {
	Name      string
	Awareness map[string]bool // 出口名 -> 是否透传，覆盖路由基线
}

func main() {
	outDir := flag.String("out", "analysis/canary/out", "网关日志与对账报告输出目录")
	flag.Parse()

	routes := buildRoutes()
	scenarios := []scenario{
		{Name: "baseline", Awareness: map[string]bool{}}, // 现状：按各中间件基线能力
		{Name: "partial", Awareness: map[string]bool{ // 只升级 H2 的第二跳
			"H2:egress-2": true,
		}},
		{Name: "forced", Awareness: allAware(routes)}, // 强制透传：所有出口认识标签
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fail(err)
	}
	rng := rand.New(rand.NewSource(20261206))

	var report strings.Builder
	for _, sc := range scenarios {
		recs := simulate(sc, routes, rng)
		logPath := filepath.Join(*outDir, "gateway_"+sc.Name+".log")
		if err := writeLog(logPath, recs); err != nil {
			fail(err)
		}
		report.WriteString(aggregate(sc, routes, recs, logPath))
		report.WriteString("\n")
	}

	reportPath := filepath.Join(*outDir, "reconciliation.txt")
	if err := os.WriteFile(reportPath, []byte(report.String()), 0o644); err != nil {
		fail(err)
	}
	fmt.Print(report.String())
	fmt.Printf("报告已写入 %s\n", reportPath)
}

// buildRoutes 构造四组代表路由，跳数分别为 2、4、7、10，目标比例均为 50%。
func buildRoutes() []Route {
	return []Route{
		{
			Group:  "H2",
			Volume: 800,
			Egresses: []Egress{
				{Name: "H2:egress-1", Kind: "mesh-sidecar", Aware: true},
				{Name: "H2:egress-2", Kind: "legacy-http-client", Aware: false},
			},
		},
		{
			Group:  "H4",
			Volume: 600,
			Egresses: []Egress{
				{Name: "H4:egress-1", Kind: "mesh-sidecar", Aware: true},
				{Name: "H4:egress-2", Kind: "grpc-interceptor", Aware: true},
				{Name: "H4:egress-3", Kind: "raw-tcp-relay", Aware: false},
				{Name: "H4:egress-4", Kind: "legacy-http-client", Aware: false},
			},
		},
		{
			// 中间丢标签：第三跳的日志代理剥掉未知头，后面 4 跳虽然认识标签也收不到。
			Group:  "H7",
			Volume: 400,
			Egresses: []Egress{
				{Name: "H7:egress-1", Kind: "mesh-sidecar", Aware: true},
				{Name: "H7:egress-2", Kind: "grpc-interceptor", Aware: true},
				{Name: "H7:egress-3", Kind: "logging-proxy", Aware: false},
				{Name: "H7:egress-4", Kind: "service-mesh-proxy", Aware: true},
				{Name: "H7:egress-5", Kind: "grpc-interceptor", Aware: true},
				{Name: "H7:egress-6", Kind: "service-mesh-proxy", Aware: true},
				{Name: "H7:egress-7", Kind: "grpc-interceptor", Aware: true},
			},
		},
		{
			Group:  "H10",
			Volume: 200,
			Egresses: []Egress{
				{Name: "H10:egress-1", Kind: "mesh-sidecar", Aware: true},
				{Name: "H10:egress-2", Kind: "legacy-http-client", Aware: false},
				{Name: "H10:egress-3", Kind: "raw-tcp-relay", Aware: false},
				{Name: "H10:egress-4", Kind: "legacy-http-client", Aware: false},
				{Name: "H10:egress-5", Kind: "raw-tcp-relay", Aware: false},
				{Name: "H10:egress-6", Kind: "logging-proxy", Aware: false},
				{Name: "H10:egress-7", Kind: "legacy-http-client", Aware: false},
				{Name: "H10:egress-8", Kind: "raw-tcp-relay", Aware: false},
				{Name: "H10:egress-9", Kind: "logging-proxy", Aware: false},
				{Name: "H10:egress-10", Kind: "legacy-http-client", Aware: false},
			},
		},
	}
}

func allAware(routes []Route) map[string]bool {
	m := make(map[string]bool)
	for _, r := range routes {
		for _, e := range r.Egresses {
			m[e.Name] = true
		}
	}
	return m
}

// awareOf 返回某情景下出口的实际透传能力。
func awareOf(sc scenario, e Egress) bool {
	if v, ok := sc.Awareness[e.Name]; ok {
		return v
	}
	return e.Aware
}

// effectivePassthrough 返回有效透传跳数 t：第一个不认识标签的出口之前的跳数；
// 若全程透传则 t = B。
func effectivePassthrough(sc scenario, egresses []Egress) int {
	for i, e := range egresses {
		if !awareOf(sc, e) {
			return i
		}
	}
	return len(egresses)
}

// awareCount 统计认识标签的出口数 t_aware（含首丢点之后“认识但收不到”的）。
func awareCount(sc scenario, egresses []Egress) int {
	n := 0
	for _, e := range egresses {
		if awareOf(sc, e) {
			n++
		}
	}
	return n
}

// simulate 按路由逐请求、逐出口打标签并产出网关日志记录。
func simulate(sc scenario, routes []Route, rng *rand.Rand) []Record {
	var recs []Record
	reqSeq := 0
	for _, r := range routes {
		for n := 0; n < r.Volume; n++ {
			reqSeq++
			// 网关按 p=50% 决定灰度分支，仅灰度请求被打标签。
			canary := rng.Float64() < targetCanary
			labelAlive := canary
			for i, e := range r.Egresses {
				// 该跳中间件若不认识标签，出站消息上的标签即被剥掉：
				// 本跳路由判定与下游收到的标签都按出站状态记账。
				outboundAlive := labelAlive && awareOf(sc, e)
				recs = append(recs, Record{
					Scenario:     sc.Name,
					Group:        r.Group,
					ReqID:        reqSeq,
					EgressIndex:  i + 1,
					EgressName:   e.Name,
					LabelPresent: outboundAlive,
					RoutedCanary: outboundAlive,
				})
				labelAlive = outboundAlive
			}
		}
	}
	return recs
}

func writeLog(path string, recs []Record) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	if err := w.Write([]string{
		"scenario", "group", "req_id", "egress_index", "egress_name",
		"label_present", "routed_canary",
	}); err != nil {
		return err
	}
	for _, r := range recs {
		if err := w.Write([]string{
			r.Scenario, r.Group, strconv.Itoa(r.ReqID), strconv.Itoa(r.EgressIndex),
			r.EgressName, b2s(r.LabelPresent), b2s(r.RoutedCanary),
		}); err != nil {
			return err
		}
	}
	return nil
}

// hopStat 是某个路由在某一跳上的日志聚合。
type hopStat struct {
	index       int
	name        string
	aware       bool
	presentRate float64 // 入站标签在持率
	canaryShare float64 // 实际灰度分流比
}

func aggregate(sc scenario, routes []Route, recs []Record, logPath string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "================ 情景 %s ================\n", sc.Name)
	fmt.Fprintf(&b, "日志来源: %s (%d 条)\n", logPath, len(recs))
	fmt.Fprintf(&b, "目标灰度比例 p = %.0f%%\n\n", targetCanary*100)

	// 从日志记录聚合：group -> egressIndex -> 计数。
	type counters struct{ present, canary, total int }
	byGroup := map[string]map[int]*counters{}
	for _, r := range recs {
		if byGroup[r.Group] == nil {
			byGroup[r.Group] = map[int]*counters{}
		}
		c := byGroup[r.Group][r.EgressIndex]
		if c == nil {
			c = &counters{}
			byGroup[r.Group][r.EgressIndex] = c
		}
		c.total++
		if r.LabelPresent {
			c.present++
		}
		if r.RoutedCanary {
			c.canary++
		}
	}

	var bld strings.Builder
	bld.WriteString("组   跳数B 感知t_aware 透传t_eff 首丢出口            预测R=p·t/B 实测R   预测偏差  目标偏差\n")
	bld.WriteString(strings.Repeat("-", 100) + "\n")

	var globalCanary, globalLines int
	for _, r := range routes {
		B := len(r.Egresses)
		tAware := awareCount(sc, r.Egresses)
		tEff := effectivePassthrough(sc, r.Egresses)
		pred := targetCanary * float64(tEff) / float64(B)

		firstDrop := "（无，全程透传）"
		if tEff < B {
			firstDrop = fmt.Sprintf("%s/%s", r.Egresses[tEff].Name, r.Egresses[tEff].Kind)
		}

		var hops []hopStat
		groupCanary, groupLines := 0, 0
		for i, e := range r.Egresses {
			c := byGroup[r.Group][i+1]
			hs := hopStat{
				index:       i + 1,
				name:        e.Name,
				aware:       awareOf(sc, e),
				presentRate: float64(c.present) / float64(c.total),
				canaryShare: float64(c.canary) / float64(c.total),
			}
			hops = append(hops, hs)
			groupCanary += c.canary
			groupLines += c.total
		}
		obs := float64(groupCanary) / float64(groupLines)
		globalCanary += groupCanary
		globalLines += groupLines

		fmt.Fprintf(&bld, "%-4s %4d %9d %10d %-22s %9.2f%% %7.2f%%  %+6.2fpp  %+6.2fpp\n",
			r.Group, B, tAware, tEff, firstDrop, pred*100, obs*100,
			(obs-pred)*100, (obs-targetCanary)*100)

		fmt.Fprintf(&b, "路由 %s（B=%d，请求数 %d）逐跳日志：\n", r.Group, B, r.Volume)
		fmt.Fprintf(&b, "  跳  出口名              中间件类型            透传?  标签在持率  灰度分流比\n")
		for _, h := range hops {
			fmt.Fprintf(&b, "  %-3d %-20s %-20s %-5s %8.1f%%  %8.1f%%\n",
				h.index, h.name, egressKind(r, h.index), map[bool]string{true: "是", false: "否"}[h.aware],
				h.presentRate*100, h.canaryShare*100)
		}
		fmt.Fprintf(&b, "  预测 R = %.2f × %d/%d = %.2f%%；日志实测 R = %.2f%%；与目标偏差 %+.2fpp\n\n",
			targetCanary, tEff, B, pred*100, obs*100, (obs-targetCanary)*100)
	}

	globalObs := float64(globalCanary) / float64(globalLines)
	b.WriteString(bld.String())
	fmt.Fprintf(&b, "全量出口加权实测分流比 = %d/%d = %.2f%%，与目标 50%% 偏差 %+.2fpp\n",
		globalCanary, globalLines, globalObs*100, (globalObs-targetCanary)*100)
	fmt.Fprintf(&b, "等价透传跳数占比 t/B = R/p = %.4f（即 %.1f%% 的出口跳仍能见到标签）\n\n",
		globalObs/targetCanary, globalObs/targetCanary*100)
	return b.String()
}

func egressKind(r Route, index int) string {
	if index < 1 || index > len(r.Egresses) {
		return "?"
	}
	return r.Egresses[index-1].Kind
}

func b2s(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
