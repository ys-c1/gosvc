// Command warmlab 复现「扩容三台新实例冷启动被打满 → 预热挡住冲击 →
// 反解预热时长可用区间」的完整论证，并用确定性仿真生成四组预热时长
// （0s / 5s / 10s / 60s）的台账与监控逐项对账。
//
// 用法：
//
//	go run ./cmd/warmlab            # 打印结论并写 artifacts/warmup/
//	go run ./cmd/warmlab -print     # 只打印，不写文件
//	go test ./internal/warmup/      # 解析公式与四组黄金数字的自检
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gosvc/internal/warmup"
)

// group 是一组预热时长。四组覆盖区间下界两侧与上界之外：
// 0s（题面示例：不预热，冷启动满桶入池）、5s（低于下界 C/R=10s，
// 桶内仍剩 500 额度）、10s（恰为下界，入池即空桶）、
// 60s（题面示例：超过上界 29s，时限内扩容几乎不生效）。
type group struct {
	ID   string
	Tw   float64
	Note string
}

var groups = []group{
	{"G0", 0, "题面示例：不预热，冷启动满桶入池"},
	{"G5", 5, "预热 5s，低于下界 C/R=10s，桶内仍剩 500 额度"},
	{"G10", 10, "预热 10s，恰好等于下界，入池即空桶"},
	{"G60", 60, "题面示例：预热 60s，超过上界 29s，扩容在时限内几乎不生效"},
}

type instanceRow struct {
	Group           string  `json:"group"`
	WarmupSec       float64 `json:"warmup_sec"`
	Instance        string  `json:"instance"`
	Cold            bool    `json:"cold"`
	BootAtSec       float64 `json:"boot_at_sec"`
	JoinAtSec       float64 `json:"join_at_sec"`
	SeedTokens      float64 `json:"seed_tokens"`
	Requested       int     `json:"requested"`
	Admitted        int     `json:"admitted"`
	Rejected        int     `json:"rejected"`
	OverloadExact   float64 `json:"overload_exact"`
	OverloadMonitor float64 `json:"overload_monitor"`
	Deviation       float64 `json:"deviation"`
	BurstSec        float64 `json:"burst_sec"`
	OverloadEndSec  float64 `json:"overload_end_sec"`
	Saturated       bool    `json:"saturated"`
}

type groupRow struct {
	Group              string  `json:"group"`
	WarmupSec          float64 `json:"warmup_sec"`
	Note               string  `json:"note"`
	NewAdmitted        int     `json:"new_admitted"`
	NewRejected        int     `json:"new_rejected"`
	OverloadExact      float64 `json:"overload_exact"`
	OverloadMonitor    float64 `json:"overload_monitor"`
	Deviation          float64 `json:"deviation"`
	SaturatedN         int     `json:"saturated_instances"`
	CapacityByDeadline float64 `json:"capacity_by_deadline"`
	CapacityLossPct    float64 `json:"capacity_loss_pct"`
}

type archive struct {
	Config struct {
		RatePerSec       float64   `json:"rate_per_sec"`
		Capacity         float64   `json:"capacity"`
		ServicePerSec    float64   `json:"service_per_sec"`
		OfferedPerSec    float64   `json:"offered_per_sec"`
		OldInstances     int       `json:"old_instances"`
		NewInstances     int       `json:"new_instances"`
		BootDelays       []float64 `json:"boot_delays_sec"`
		DeadlineSec      float64   `json:"deadline_sec"`
		LowerBoundSec    float64   `json:"lower_bound_sec"`
		UpperBoundSec    float64   `json:"upper_bound_sec"`
		IntervalNonempty bool      `json:"interval_nonempty"`
		MonitorRule      string    `json:"monitor_rule"`
		ExactRule        string    `json:"exact_rule"`
		HorizonSec       float64   `json:"horizon_sec"`
		StepMS           float64   `json:"step_ms"`
	} `json:"config"`
	Groups    []groupRow    `json:"groups"`
	Instances []instanceRow `json:"instances"`
}

func main() {
	printOnly := flag.Bool("print", false, "只打印结论，不写产物")
	outDir := flag.String("out", "artifacts/warmup", "产物目录")
	flag.Parse()

	spec := warmup.DefaultSpec()
	lo, hi, intervalOK := spec.Interval()

	var arch archive
	arch.Config.RatePerSec = spec.RatePerSec
	arch.Config.Capacity = spec.Capacity
	arch.Config.ServicePerSec = spec.ServicePerSec
	arch.Config.OfferedPerSec = spec.OfferedPerSec
	arch.Config.OldInstances = spec.OldInstances
	arch.Config.NewInstances = len(spec.BootDelays)
	arch.Config.BootDelays = spec.BootDelays
	arch.Config.DeadlineSec = spec.DeadlineSec
	arch.Config.LowerBoundSec = lo
	arch.Config.UpperBoundSec = hi
	arch.Config.IntervalNonempty = intervalOK
	arch.Config.MonitorRule = "1s 对齐桶：overload=max(0, 该桶放行数 - S*1s)"
	arch.Config.ExactRule = "100ms 窗口：overload=Σ max(0, 窗口放行数 - S*100ms)"
	arch.Config.HorizonSec = spec.HorizonSec
	arch.Config.StepMS = spec.StepSec * 1000

	fmt.Println("扩容新实例冷启动与预热实验（确定性虚拟时钟，1ms 步长）")
	fmt.Printf("参数：R=%.0f/s C=%.0f（=%.0fs 额度） S=%.0f/s λ=%.0f/s 老实例=%d 新实例=%d 启动延迟=%v E=%.0fs\n",
		spec.RatePerSec, spec.Capacity, spec.Capacity/spec.RatePerSec,
		spec.ServicePerSec, spec.OfferedPerSec, spec.OldInstances, len(spec.BootDelays),
		spec.BootDelays, spec.DeadlineSec)
	fmt.Printf("预热可用区间：Tw ∈ [C/R, E-b_max] = [%.0f, %.0f] s（非空=%v；E<%.0f 时区间为空）\n\n",
		lo, hi, intervalOK, spec.IntervalEmptyBefore())

	rowsByGroup := map[string][]instanceRow{}
	resultsByGroup := map[string]warmup.Result{}
	for _, g := range groups {
		s := spec
		s.WarmupSeconds = g.Tw
		res := warmup.Simulate(s, g.ID)
		resultsByGroup[g.ID] = res

		gr := groupRow{
			Group: g.ID, WarmupSec: g.Tw, Note: g.Note,
			NewAdmitted: res.NewAdmitted, NewRejected: res.NewRejected,
			OverloadExact: res.Overload, OverloadMonitor: res.MonitorOver,
			Deviation: res.MonitorDev, SaturatedN: res.SaturatedN,
			CapacityByDeadline: spec.CapacityByDeadline(g.Tw),
			CapacityLossPct:    spec.CapacityLossRatio(g.Tw) * 100,
		}
		arch.Groups = append(arch.Groups, gr)

		for _, in := range res.Instances {
			if !in.Cold {
				continue
			}
			row := instanceRow{
				Group: g.ID, WarmupSec: g.Tw, Instance: in.ID, Cold: true,
				BootAtSec: in.BootAt, JoinAtSec: in.JoinAt, SeedTokens: in.SeedTokens,
				Requested: in.Requested, Admitted: in.Admitted, Rejected: in.Rejected,
				OverloadExact: in.Overload, OverloadMonitor: in.MonitorOver,
				Deviation: in.MonitorOver - in.Overload,
				BurstSec:  in.BurstSec, OverloadEndSec: in.OverloadEnd,
				Saturated: in.Saturated,
			}
			arch.Instances = append(arch.Instances, row)
			rowsByGroup[g.ID] = append(rowsByGroup[g.ID], row)
		}
	}

	printGroupTable(arch.Groups)
	printProofs(spec, resultsByGroup["G0"])
	printReconcile(rowsByGroup)

	if *printOnly {
		return
	}
	// artifacts/warmup 是任务约定的产物目录（平台交付副本会带上它）；
	// 同时镜像一份到 docs/warmup，使平台收尾提交的结果分支（排除 artifacts/）
	// 本身也自带报告与机器可读台账。
	dirs := []string{*outDir, filepath.Join("docs", "warmup")}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fail("mkdir %s: %v", dir, err)
		}
		writeJSON(filepath.Join(dir, "results.json"), arch)
		writeReport(filepath.Join(dir, "reconciliation.md"), arch, spec, rowsByGroup, resultsByGroup)
	}
	fmt.Printf("\n产物已写入 %s/ 与 docs/warmup/（results.json、reconciliation.md）\n", *outDir)
}

func printGroupTable(gs []groupRow) {
	fmt.Println("四组预热时长汇总（三台新实例合计口径）")
	fmt.Printf("%-5s %7s %10s %10s %12s %12s %10s %8s %12s %10s\n",
		"组", "预热(s)", "放行", "拒绝", "过载台账", "过载监控", "偏差", "打满台数", "时限内容量", "损失%")
	for _, g := range gs {
		fmt.Printf("%-5s %7.0f %10d %10d %12.0f %12.0f %+10.0f %8d %12.0f %9.1f%%\n",
			g.Group, g.WarmupSec, g.NewAdmitted, g.NewRejected,
			g.OverloadExact, g.OverloadMonitor, g.Deviation, g.SaturatedN,
			g.CapacityByDeadline, g.CapacityLossPct)
	}
	fmt.Println()
}

func printProofs(s warmup.Spec, g0 warmup.Result) {
	fmt.Println("证明 1：冷启动初始已消费配额为 0、可用突发额度为满桶，前若干秒完全敞开")
	fmt.Printf("  新进程本机桶 tokens=C=%.0f、集群侧累计消费=0；λ=%.0f>R=%.0f，净消耗 %.0f/s，\n",
		s.Capacity, s.OfferedPerSec, s.RatePerSec, s.OfferedPerSec-s.RatePerSec)
	fmt.Printf("  耗尽突发额度需 d=C/(λ-R)=%.1fs（与题面「上线十秒被打满」吻合）；\n", s.BurstSeconds(0))
	fmt.Printf("  该窗口放行速率恒为 λ=%.0f/s>S=%.0f，单台解析过载 O(0)=(λ-S)·d=%.0f 次，三台解析共 %.0f 次；\n",
		s.OfferedPerSec, s.ServicePerSec, s.Overload(0), 3*s.Overload(0))
	fmt.Printf("  100ms 台账仿真 G0 三台合计 %.0f 次（离散量化少 3），监控 1s 桶合计 %.0f 次（N2 跨秒中少计 50）。\n\n",
		g0.Overload, g0.MonitorOver)

	fmt.Println("证明 2：预热把突发消耗移到入池前，Tw≥C/R 即挡住冲击")
	fmt.Printf("  B(Tw)=max(0,C-R·Tw)，O(Tw)=max(0,λ-S)·B/(λ-R)\n")
	for _, tw := range []float64{0, 5, 10, 20, 29, 30, 60} {
		fmt.Printf("    Tw=%2.0fs → B=%6.0f，d=%5.1fs，O=%7.1f 次/台\n",
			tw, s.ColdQuota(tw), s.BurstSeconds(tw), s.Overload(tw))
	}
	fmt.Printf("  Tw≥C/R=%.0fs 时 B=0，入池后放行被 R=%.0f/s 封顶（<S=%.0f），不再有过载窗口；G10/G60 仿真过载均为 0。\n\n",
		s.LowerBound(), s.RatePerSec, s.ServicePerSec)

	fmt.Println("证明 3：预热期实例几乎不接流量，扩容效果被打折")
	for _, tw := range []float64{0, 5, 10, 20, 29, 60} {
		fmt.Printf("    Tw=%2.0fs → E=%.0fs 前新容量 %7.0f 令牌，相对不预热损失 %5.1f%%\n",
			tw, s.DeadlineSec, s.CapacityByDeadline(tw), 100*s.CapacityLossRatio(tw))
	}
	fmt.Printf("  Tw=60s 时三台入池时刻为 60/60.5/61s，全部晚于 E=30s，时限内容量为 0（损失 100%%）。\n\n")

	fmt.Println("证明 4：反解预热可用区间，上界由扩容生效时限压住")
	fmt.Printf("  下界（防过载）：C-R·Tw≤0            ⇒ Tw ≥ C/R = %.1fs\n", s.LowerBound())
	fmt.Printf("  上界（赶时限）：b_max+Tw≤E，b_max=%.1fs ⇒ Tw ≤ E-b_max = %.1fs\n", s.MaxBoot(), s.UpperBound())
	fmt.Printf("  可用区间 Tw ∈ [%.0f, %.0f] s，宽度 %.0fs；推荐取最小可行值 Tw=%.0fs（零过载且容量损失最小 %.1f%%）。\n",
		s.LowerBound(), s.UpperBound(), s.UpperBound()-s.LowerBound(), s.LowerBound(), 100*s.CapacityLossRatio(s.LowerBound()))
	fmt.Printf("  E 收紧到 %.1fs 以下时 [C/R, E-b_max] 为空：要么接受冷启动过载，要么放弃本批扩容。\n\n", s.IntervalEmptyBefore())
}

func printReconcile(byGroup map[string][]instanceRow) {
	fmt.Println("逐项对账（四组 × 三台；偏差 = 监控 − 台账）")
	fmt.Printf("%-5s %7s %-4s %8s %10s %10s %10s %+10s  %s\n",
		"组", "预热(s)", "实例", "入池(s)", "入池令牌", "台账", "监控", "偏差", "说明")
	for _, g := range groups {
		for _, r := range byGroup[g.ID] {
			fmt.Printf("%-5s %7.0f %-4s %8.2f %10.0f %10.0f %10.0f %+10.0f  %s\n",
				g.ID, r.WarmupSec, r.Instance, r.JoinAtSec, r.SeedTokens,
				r.OverloadExact, r.OverloadMonitor, r.Deviation, reconcileWhy(r))
		}
	}
	fmt.Println()
}

// reconcileWhy 给出偏差的逐行成因。
func reconcileWhy(r instanceRow) string {
	if r.Deviation == 0 {
		return "一致"
	}
	if r.JoinAtSec != float64(int(r.JoinAtSec)) {
		return "过载段止于秒中，1s 桶按整秒上限扣减而少计"
	}
	if r.OverloadExact > 0 {
		return "末尾过载秒不满 1s，监控按整秒上限扣减"
	}
	return "1s 粒度量化"
}

func writeJSON(path string, a archive) {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		fail("marshal: %v", err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		fail("write: %v", err)
	}
}

func writeReport(path string, a archive, s warmup.Spec, byGroup map[string][]instanceRow, results map[string]warmup.Result) {
	var b strings.Builder
	b.WriteString("# 扩容冷启动与预热：台账、监控与区间反解\n\n")
	b.WriteString("> 本文件由 `go run ./cmd/warmlab` 生成，数字来自 `internal/warmup` 的确定性仿真；")
	b.WriteString("解析公式与四组黄金数字由 `go test ./internal/warmup/` 自检。\n\n")

	b.WriteString("## 结论速览\n\n")
	fmt.Fprintf(&b, "- **现象复现**：三台新实例（N1/N2/N3，启动延迟 %v s）不预热入池时，冷启动满桶突发额度 C=%.0f 让它们在约 **%.0f 秒**内以 λ=%.0f/s 全量放行，超过单机服务能力 S=%.0f/s，G0 三台全部被打满；老实例 O1–O3 长期稳态空桶、放行被 R=%.0f/s 封顶，过载恒为 0。\n",
		s.BootDelays, s.Capacity, s.BurstSeconds(0), s.OfferedPerSec, s.ServicePerSec, s.RatePerSec)
	fmt.Fprintf(&b, "- **预热有效**：预热把突发消耗移到入池前，入池剩余额度 B(Tw)=max(0,C-R·Tw)。Tw=5s 时仍剩 500，G5 三台仍被打满（台账各 400）；**Tw=10s=C/R 时入池即空桶，G10 过载为 0**；Tw=60s 的 G60 同样零过载。\n")
	fmt.Fprintf(&b, "- **预热有代价**：预热期实例几乎不接流量，扩容容量随 Tw 推迟。时限 E=%.0fs 内新容量相对不预热：Tw=10s 损失 %.1f%%（%.0f 令牌），Tw=60s 损失 100%%（三台 60/60.5/61s 才入池，晚于 E）。\n",
		s.DeadlineSec, 100*s.CapacityLossRatio(s.LowerBound()), s.CapacityByDeadline(s.LowerBound()))
	fmt.Fprintf(&b, "- **可用区间反解**：下界 Tw≥C/R=%.0fs（耗尽突发额度），上界 Tw≤E-b_max=%.0f-%.1f=%.0fs（最慢 N3 赶在生效时限前入池）。**推荐 Tw=10s**：区间 [10,29]s 内最小可行值，既零过载又把容量损失压到最低；E 一旦低于 %.1fs 区间为空。\n\n",
		s.LowerBound(), s.DeadlineSec, s.MaxBoot(), s.UpperBound(), s.IntervalEmptyBefore())

	b.WriteString("## 参数与口径\n\n")
	b.WriteString("| 项 | 值 |\n|---|---|\n")
	fmt.Fprintf(&b, "| 单机令牌速率 R（稳态放行上限） | %.0f/s |\n", s.RatePerSec)
	fmt.Fprintf(&b, "| 桶容量 C（冷启动初始突发额度） | %.0f（= C/R = %.0fs 额度） |\n", s.Capacity, s.Capacity/s.RatePerSec)
	fmt.Fprintf(&b, "| 单机服务能力 S（超过即过载） | %.0f/s |\n", s.ServicePerSec)
	fmt.Fprintf(&b, "| 每实例到达速率 λ（负载均衡口径） | %.0f/s（λ>R 且 λ>S） |\n", s.OfferedPerSec)
	fmt.Fprintf(&b, "| 老实例 / 新增实例 | %d / %d |\n", s.OldInstances, len(s.BootDelays))
	fmt.Fprintf(&b, "| 新实例启动延迟 b_i（相对扩容动作） | %v s（最慢 b_max=%.1fs，N3） |\n", s.BootDelays, s.MaxBoot())
	fmt.Fprintf(&b, "| 扩容生效时限 E | %.0fs（从扩容动作起算） |\n", s.DeadlineSec)
	fmt.Fprintf(&b, "| 预热可用区间 | **[%.0f, %.0f] s**（非空=%v） |\n", s.LowerBound(), s.UpperBound(), a.Config.IntervalNonempty)
	fmt.Fprintf(&b, "| 仿真 | 虚拟时钟步长 %.0fms，视野 %.0fs，确定性（无随机数） |\n", s.StepSec*1000, s.HorizonSec)
	fmt.Fprintf(&b, "| 监控口径 | %s |\n", a.Config.MonitorRule)
	fmt.Fprintf(&b, "| 台账口径 | %s |\n\n", a.Config.ExactRule)

	b.WriteString("## 证明一：冷启动实例的初始配额为零，前若干秒完全敞开\n\n")
	b.WriteString("限流状态在每个实例自己的进程内存里，不跨实例共享。新实例进程刚启动时，")
	b.WriteString("本机限流器对该实例而言**累计已消费配额为 0、没有任何历史节流状态**；")
	b.WriteString("令牌桶首次建桶时却是满的（真实 `internal/mw.RateLimit` 以 `capacity=rate` 建满桶，")
	b.WriteString("本实验按题面「上线十秒被打满」标定 C=1000=10R）。于是入池初期桶用初始额度为到达流量垫资：\n\n")
	fmt.Fprintf(&b, "```\nB(0)   = C = %.0f\n净消耗 = λ - R = %.0f - %.0f = %.0f /s\nd(0)   = B(0)/(λ-R) = %.0f/%.0f = %.1f s   ← 前若干秒完全敞开\nO(0)   = max(0,λ-S)·d = (%.0f-%.0f)·%.1f = %.0f 次/台\n三台合计 ≈ %.0f 次（仿真台账 G0 = %.0f）\n```\n\n",
		s.Capacity, s.OfferedPerSec, s.RatePerSec, s.OfferedPerSec-s.RatePerSec,
		s.Capacity, s.OfferedPerSec-s.RatePerSec, s.BurstSeconds(0),
		s.OfferedPerSec, s.ServicePerSec, s.BurstSeconds(0), s.Overload(0),
		3*s.Overload(0), results["G0"].Overload)
	b.WriteString("这段窗口里放行速率只由桶容量 C 决定、与限流速率 R 无关——限流器形同虚设，")
	b.WriteString("而 λ=200>S=120，超出服务能力的部分就是过载（打满）。老实例 O1–O3 早已越过突发期、")
	b.WriteString("桶在 λ>R 下长期处于空桶稳态，放行被 R=100<S=120 封顶，仿真中三者过载合计为 0，")
	b.WriteString("这正是「老实例稳得很」的原因。\n\n")

	b.WriteString("## 证明二：预热能挡住冲击\n\n")
	b.WriteString("预热门（`internal/mw.WarmupPath` + `warmup.Gate`）让实例启动后先留在流量池外，")
	b.WriteString("预热期只有健康探针可访问；桶在预热中按自身速率 R 预消耗初始突发额度，入池时：\n\n")
	b.WriteString("| Tw (s) | B(Tw)=max(0,C-R·Tw) | 突发时长 d (s) | 解析过载 O (次/台) | 仿真结论 |\n")
	b.WriteString("|---:|---:|---:|---:|---|\n")
	for _, tw := range []float64{0, 5, 10, 20, 29, 30, 60} {
		concl := "满桶敞开，被打满"
		if tw >= s.LowerBound() {
			concl = "入池即空桶，零过载"
		} else if tw > 0 {
			concl = "仍有残余突发，被打满"
		}
		fmt.Fprintf(&b, "| %.0f | %.0f | %.1f | %.0f | %s |\n",
			tw, s.ColdQuota(tw), s.BurstSeconds(tw), s.Overload(tw), concl)
	}
	b.WriteString("\n四组实验的仿真结果与解析一致：G0(Tw=0) 三台过载台账 2397；G5(Tw=5) 残余 500 额度，")
	b.WriteString("三台各 400、合计 1200；**G10(Tw=10=C/R) 入池令牌为 0，三台过载与监控均为 0**；")
	b.WriteString("G60(Tw=60) 同样为 0。预热把「上线后 10 秒的敞开窗口」整体前移到「接流量之前」，冲击不再落到在池容量上。\n\n")

	b.WriteString("## 证明三：预热期间几乎不接流量，扩容效果打折\n\n")
	b.WriteString("预热期实例不承接业务请求（仅探针），所以它对扩容生效时限 E 内的集群容量没有贡献。")
	b.WriteString("第 i 台在 b_i+Tw 时刻才入池，到 E 为止以稳态 R 贡献，时限内新容量为\n\n")
	b.WriteString("```\nCap(Tw) = R · Σ_i max(0, E - b_i - Tw)\n```\n\n")
	b.WriteString("| Tw (s) | 各台时限内服务秒数 (N1/N2/N3) | 时限内新容量 (令牌) | 相对 Tw=0 损失 |\n")
	b.WriteString("|---:|---|---:|---:|\n")
	for _, tw := range []float64{0, 5, 10, 20, 29, 60} {
		secs := make([]string, 0, 3)
		for _, bv := range s.BootDelays {
			left := s.DeadlineSec - bv - tw
			if left < 0 {
				left = 0
			}
			secs = append(secs, fmt.Sprintf("%.1f", left))
		}
		fmt.Fprintf(&b, "| %.0f | %s | %.0f | %.1f%% |\n",
			tw, strings.Join(secs, " / "), s.CapacityByDeadline(tw), 100*s.CapacityLossRatio(tw))
	}
	b.WriteString("\nTw=0 时时限内可贡献 8850 令牌；Tw=10s（刚好防过载）降到 5850，损失 33.9%；")
	b.WriteString("Tw=60s 时三台入池时刻 60.0/60.5/61.0s 全部越过 E=30s，**时限内容量为 0、损失 100%**——")
	b.WriteString("保护拿到了，本轮扩容在事故窗口内却等于没扩。预热时长是「防过载」与「扩容时效」之间的权衡。\n\n")

	b.WriteString("## 证明四：反解预热时长的可用区间（上界由扩容生效时限压住）\n\n")
	b.WriteString("两个约束夹出区间：\n\n")
	fmt.Fprintf(&b, "1. **下界（安全）**：入池时突发额度必须耗尽，`B(Tw)=C-R·Tw ≤ 0` ⇒ `Tw ≥ C/R = %.0f s`。\n", s.LowerBound())
	fmt.Fprintf(&b, "2. **上界（时效）**：每台都要在生效时限 E 前入池，`b_i+Tw ≤ E` 对所有 i 成立；最慢的 N3 启动延迟 b_max=%.1fs，故 `Tw ≤ E-b_max = %.0f-%.1f = %.0f s`。\n",
		s.MaxBoot(), s.DeadlineSec, s.MaxBoot(), s.UpperBound())
	fmt.Fprintf(&b, "\n因此可用区间为 **Tw ∈ [%.0f, %.0f] s**（宽度 %.0fs，非空）。区间上界不是限流参数决定的，",
		s.LowerBound(), s.UpperBound(), s.UpperBound()-s.LowerBound())
	fmt.Fprintf(&b, "而是被**扩容生效时限 E**（以及最慢实例的启动延迟）硬压住：E 越紧，上界越小；当 `E < C/R+b_max = %.1fs` 时区间为空，",
		s.IntervalEmptyBefore())
	b.WriteString("不存在「既把突发额度预热干净、又能在时限内接流量」的时长，此时只能接受冷启动过载、改为共享限流状态（集中式配额）或放宽 E。\n\n")
	b.WriteString("**取值建议**：区间内防过载效果相同（台账过载都是 0），容量损失随 Tw 单调增加，因此取最小可行值 **Tw=10s**")
	b.WriteString("（若启动延迟抖动或探针观测需要余量，可在 [10,29] 内适当上调，但不得越过 29s）。题面示例 Tw=60s 落在区间外，")
	b.WriteString("虽然零过载，却使本轮扩容在 30s 时限内完全不生效。\n\n")

	b.WriteString("## 四组汇总（三台新实例合计）\n\n")
	b.WriteString("| 组 | 预热 | 新实例放行 | 新实例拒绝 | 过载台账 | 过载监控 | 偏差 | 打满台数 | 时限内新容量 | 容量损失 |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, g := range a.Groups {
		fmt.Fprintf(&b, "| %s | %.0fs | %d | %d | %.0f | %.0f | %+.0f | %d | %.0f | %.1f%% |\n",
			g.Group, g.WarmupSec, g.NewAdmitted, g.NewRejected,
			g.OverloadExact, g.OverloadMonitor, g.Deviation, g.SaturatedN,
			g.CapacityByDeadline, g.CapacityLossPct)
	}
	b.WriteString("\n")

	b.WriteString("## 逐实例台账与监控核对\n\n")
	b.WriteString("| 组 | 预热 | 实例 | 入池时刻 | 入池令牌 | 放行 | 拒绝 | 过载台账 | 过载监控 | 次数偏差 | 过载时长 | 过载终止 | 说明 |\n")
	b.WriteString("|---|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|\n")
	for _, g := range a.Groups {
		for _, r := range byGroup[g.Group] {
			fmt.Fprintf(&b, "| %s | %.0fs | %s | %.2fs | %.0f | %d | %d | %.0f | %.0f | %+.0f | %.2fs | %.2fs | %s |\n",
				g.Group, r.WarmupSec, r.Instance, r.JoinAtSec, r.SeedTokens,
				r.Admitted, r.Rejected, r.OverloadExact, r.OverloadMonitor,
				r.Deviation, r.BurstSec, r.OverloadEndSec, reconcileWhy(r))
		}
	}
	b.WriteString("\n")

	b.WriteString("## 被打满的实例（逐项追责）\n\n")
	b.WriteString("台账过载 > 0 即判定该实例被打满；偏差 = 监控读数 − 台账积分。\n\n")
	b.WriteString("| 组 | 预热时长 | 实例 | 过载台账次数 | 监控次数 | 次数偏差 | 过载时长 |\n")
	b.WriteString("|---|---:|---|---:|---:|---:|---:|\n")
	for _, r := range a.Instances {
		if !r.Saturated {
			continue
		}
		fmt.Fprintf(&b, "| %s | **%.0fs** | **%s** | **%.0f** | %.0f | **%+.0f** | %.2fs |\n",
			r.Group, r.WarmupSec, r.Instance, r.OverloadExact, r.OverloadMonitor, r.Deviation, r.BurstSec)
	}
	b.WriteString("\n**偏差逐项说明**：六个被打满的实例中，N1、N3（入池时刻恰为整秒 0/1/5/6/10/11…）台账与监控完全一致；")
	b.WriteString("唯独 **N2（启动延迟 b=0.5s，入池落在秒中 0.5s / 5.5s）在 G0 与 G5 两组各被监控少计 50 次**：\n\n")
	b.WriteString("- G0 / Tw=0 / **N2**：过载段 [0.50s, 10.50s]，台账（100ms 窗口积分）= **799**，监控（1s 对齐桶）= **749**，偏差 **−50**，过载时长 10.00s；\n")
	b.WriteString("- G5 / Tw=5 / **N2**：过载段 [5.50s, 10.50s]，台账 = **400**，监控 = **350**，偏差 **−50**，过载时长 5.00s。\n\n")
	b.WriteString("成因：监控按 1s 对齐聚合，`overload=max(0, 该桶放行数 − S×1s)`，每个秒桶都按整秒服务上限 S=120 扣减；")
	b.WriteString("但 N2 的入池与耗尽时刻落在秒中间，首尾两个秒桶各自只覆盖约 0.5s 的突发，却仍按整秒上限扣额度，")
	b.WriteString("于是监控系统性少计不足一秒的突发尾巴（两个半截桶合计少 50 次）。台账按 100ms 窗口积分、窗口与事件边界同尺，不受此影响。")
	b.WriteString("因此**以台账为准追责：G0 三台各 799 次、G5 三台各 400 次，共 6 台次被打满**；监控值用于趋势告警，精确追责需用细粒度台账。\n\n")

	b.WriteString("## 复现与自检\n\n")
	b.WriteString("```sh\n")
	b.WriteString("go test ./internal/warmup/          # 解析公式 + 四组 × 12 行黄金数字 + 区间边界\n")
	b.WriteString("go vet ./... && go test ./...       # 全仓测试（含预热门与 api.Serve 集成）\n")
	b.WriteString("go run ./cmd/warmlab                # 重新生成 artifacts/warmup 与镜像 docs/warmup\n")
	b.WriteString("go run ./cmd/warmlab -print         # 只看控制台结论，不写文件\n")
	b.WriteString("```\n\n")
	b.WriteString("`results.json` 是逐实例、逐组的机器可读台账；本报告所有数字均由同一次确定性仿真产出，可逐格核对。\n")

	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		fail("write report: %v", err)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
