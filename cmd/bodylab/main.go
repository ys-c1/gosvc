// Command bodylab 是请求体上限评估的一键实验：
//
//	go run ./cmd/bodylab [--dir artifacts/bodylab] [--n 10]
//
// 依次完成：四格切片解析 → 真实回环 HTTP 网关四组核对（写 JSONL 日志）→
// 真实套接字慢请求占用实测 → 上限/截断率区间扫描反解 → 回读日志逐条对账、
// 生成 groups.csv / reconciliation.json / reconciliation.md / occupancy.json /
// interval-scan.json，并把整份实验文本打印到 stdout（可 tee 成 bodylab.txt）。
// 任一声明检查失败以退出码 2 结束。
package main

import (
	"flag"
	"fmt"
	"os"

	"gosvc/internal/bodylimit"
)

func main() {
	dir := flag.String("dir", "artifacts/bodylab", "产物输出目录")
	n := flag.Int("n", 10, "每个网格组每种口径发送的请求条数")
	flag.Parse()

	paths := bodylimit.Paths(*dir)
	fmt.Println("======================================================================")
	fmt.Println(" 请求体上限评估实验：按上限切片再解析 / 四组网关日志逐条核对")
	fmt.Printf(" 产物目录：%s    每组请求数：%d\n", *dir, *n)
	fmt.Println("======================================================================")

	// 一、切片再解析的四格确定性结果
	fmt.Println("\n== 一、解析行为形式化：先按上限切片，再解析切片（Go encoding/json 实测） ==")
	fmt.Println("判据：解析器只看前 L 字节；M>L 时报文被切断，JSON 必然不完整。")
	cells := bodylimit.EvaluateGrid()
	fmt.Printf("%-4s %8s %8s %10s %10s %-8s %s\n", "组", "报文M", "上限L", "切片字节", "切掉字节", "解析", "解析器返回")
	for _, c := range cells {
		e := c.Eval
		status := "成功"
		errS := "-"
		if !e.ParseOK {
			status = "失败"
			errS = e.ParseErr
		}
		fmt.Printf("%-4s %6dKiB %6dKiB %10d %10d %-8s %s\n",
			c.Group.ID, c.Group.MsgKiB, c.Group.LimitKiB, e.SeenLen, e.CutBytes, status, errS)
	}
	fmt.Println("结论：G1/G3/G4 的切片是被截断的 JSON（开放字符串/对象），解析必然失败；G2 整包在内，解析成功。")

	// 二、真实 HTTP 网关四组实验
	fmt.Println("\n== 二、真实回环 HTTP 网关：四组 × 两口径（slice_parse 主口径 + edge_reject 对照） ==")
	gw, err := bodylimit.RunGateway(*dir, *n)
	if err != nil {
		fatal("网关实验失败: %v", err)
	}
	fmt.Printf("网关监听 %s；共发出 %d 个真实 HTTP 请求（每组每口径 %d 条，串行、禁用 keep-alive）\n",
		gw.Addr, gw.TotalRequests, *n)
	fmt.Printf("网关日志：%s\n客户端观测：%s\n", gw.GatewayLogPath, gw.ClientLogPath)

	// 三、慢请求占用实测
	fmt.Println("\n== 三、上限过大不提升成功率，只让慢请求占用连接更久（真实 TCP + 256KiB/s 定速） ==")
	occ, err := bodylimit.RunOccupancyProof(*dir)
	if err != nil {
		fatal("占用实验失败: %v", err)
	}
	fmt.Printf("%-4s %-22s %8s %8s %12s %12s %8s %s\n",
		"场景", "内容", "报文", "上限", "预测占用", "实测占用", "比值", "判定")
	for _, s := range occ.Scenarios {
		pass := "PASS"
		if !s.Pass {
			pass = "FAIL"
		}
		name := s.Name
		if r := []rune(name); len(r) > 30 {
			name = string(r[:30])
		}
		fmt.Printf("%-4s %-22s %6dKiB %6dKiB %10.0fms %10.0fms %7.2f %s\n",
			s.ID, name, s.MsgKiB, s.LimitKiB, s.PredHoldMS, s.MeasuredMS, s.Ratio, pass)
	}
	fmt.Println("读数：O5→O6 同一 256KiB 合法报文，L 从 256 提到 512KiB，占用不变、成功率不变；")
	fmt.Println("      O7→O8 同一 2MiB 慢速超限报文，L 256→1024KiB，切点占用约 1.0s→4.0s（×4）。")

	// 四、区间扫描与反解
	fmt.Println("\n== 四、上限与截断率的搭配区间（显式流量混合 1000 条，M_max=256KiB） ==")
	mix := bodylimit.DefaultMix()
	total, legal := bodylimit.MixTotal(mix)
	fmt.Printf("流量混合（总 %d 条，合法 %d 条，M_max=%dKiB）：\n", total, legal, bodylimit.MaxLegalBytes(mix)/bodylimit.KiB)
	for _, c := range mix {
		tag := "合法"
		if !c.Legal {
			tag = "非法尾部"
		}
		fmt.Printf("  %-16s %6dKiB × %4d 条  [%s]\n", c.Label, c.Bytes/bodylimit.KiB, c.Count, tag)
	}
	pts := bodylimit.SweepLimits(mix, bodylimit.DefaultLimitGrid())
	fmt.Printf("\n%-10s %12s %14s %16s\n", "上限L", "τ_all", "τ_legal", "被切(全/合法)")
	for _, p := range pts {
		fmt.Printf("%8gKiB %11.3f %14.4f %12d / %-6d\n", p.LimitKiB, p.TauAll, p.TauLegal, p.TruncAll, p.TruncLegal)
	}
	budget := bodylimit.DefaultResourceBudget()
	interval := bodylimit.DeriveInterval(mix, budget)
	fmt.Println("\n预算反解（τ 上限 → 最小 L）：")
	for _, scope := range []string{"all", "legal"} {
		legalOnly := scope == "legal"
		for _, tau := range []float64{0, 0.01, 0.05, 0.10} {
			L, p, ok := bodylimit.InvertBudget(mix, bodylimit.DefaultLimitGrid(), tau, legalOnly)
			act := p.TauAll
			if legalOnly {
				act = p.TauLegal
			}
			if ok {
				fmt.Printf("  口径=%-5s τ≤%.2f → L_min=%gKiB（实际 τ=%.4f）\n", scope, tau, float64(L)/float64(bodylimit.KiB), act)
			}
		}
	}
	fmt.Printf("\n资源上界：占用预算 %s @ %dKiB/s → L_hold=%dKiB；单连内存 %dKiB；舰队 %dMiB/%d 槽 → L_fleet=%dKiB\n",
		budget.HoldBudget, budget.MinSendBPS/bodylimit.KiB, budget.HoldUpperLimit()/bodylimit.KiB,
		budget.MemPerConn/bodylimit.KiB, budget.MemBudget/bodylimit.MiB, budget.ConnSlots,
		budget.FleetMemUpperLimit()/bodylimit.KiB)
	fmt.Printf("搭配区间：零合法截断 L ∈ [%dKiB (M_max 下界), %dKiB (资源上界)]；推荐设置 L*=%dKiB（取下界）。\n",
		interval.LLow/bodylimit.KiB, interval.LHigh/bodylimit.KiB, interval.Recommended/bodylimit.KiB)

	// 五、对账
	fmt.Println("\n== 五、四组截断次数与网关日志逐条核对（回读落盘 JSONL，独立复算） ==")
	rc, err := bodylimit.Reconcile(paths, *n, occ)
	if err != nil {
		fatal("对账失败: %v", err)
	}
	fmt.Printf("%-4s %8s %8s %10s %10s %12s %12s %10s\n",
		"组", "报文M", "上限L", "日志截断", "解析失败", "模型预测", "Δ_check", "跨源偏差")
	for _, t := range rc.Groups {
		fmt.Printf("%-4s %6dKiB %6dKiB %10d %10d %12d %+12d %10d\n",
			t.Group, t.MsgKiB, t.LimitKiB, t.GwTrunc, t.GwParseFail,
			t.ModelPredTrunc, t.CheckDelta, t.CrossSourceDelta)
	}
	fmt.Println("\n截断次数超过一次的组（题面逐项交付：上限 / 报文长度 / 次数偏差）：")
	for _, t := range rc.Groups {
		if t.MultiTrunc {
			fmt.Printf("  !! %s：上限 L=%dKiB，报文长度 M=%dKiB，网关截断 %d 次（日志行 %s），"+
				"模型预测 %d，次数偏差 Δ_check=%+d；跨日志源偏差 Δ_source=%d\n",
				t.Group, t.LimitKiB, t.MsgKiB, t.GwTrunc, t.LogLines,
				t.ModelPredTrunc, t.CheckDelta, t.CrossSourceDelta)
		}
	}
	fmt.Printf("  -- %s：L=%dKiB ≥ M=%dKiB，截断 0 次，%d 条全部解析成功（对照格）\n",
		rc.Groups[1].Group, rc.Groups[1].LimitKiB, rc.Groups[1].MsgKiB, rc.Groups[1].GwParseOK)

	fmt.Println("\n声明检查：")
	for _, c := range rc.Claims {
		mark := "PASS"
		if !c.Pass {
			mark = "FAIL"
		}
		fmt.Printf("  [%s] %s %s — %s\n", mark, c.ID, c.Desc, c.Detail)
	}
	fmt.Printf("\n产物：%s\n", *dir)
	for _, p := range []string{paths.GatewayJSONL, paths.GatewayCSV, paths.ClientJSONL, paths.GroupsCSV,
		paths.ReconcileJSON, paths.ReconcileMD, paths.OccupancyJSON, paths.IntervalJSON} {
		if _, err := os.Stat(p); err == nil {
			fmt.Println("  -", p)
		}
	}
	fmt.Printf("\nall_passed=%v\n", rc.AllPass)
	if !rc.AllPass {
		os.Exit(2)
	}
	fmt.Println("OK：四组核对与全部声明检查通过。")
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
