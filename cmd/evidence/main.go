// Command evidence 一键生成健康三态与滚动发布的全部实证产物：
//
//	artifacts/startup-groups.json    四组启动耗时 × 三策略 × 50/200ms 超时的确定性回放
//	artifacts/release-records.json   四组发布记录台账（独立网格聚合）
//	artifacts/reconciliation.json    错误率与发布记录核对结果（含 >1% 明细判定）
//	artifacts/reconciliation.md      核对表（Markdown）
//	artifacts/health-state-trace.json 真实时钟下 Unknown->...->Ready 的状态轨迹（50/200ms）
//	artifacts/http-rollout-live.json  真实 HTTP 滚动放流对照（Unknown 当就绪 vs 三段正确）
//	artifacts/evidence-run.json      运行参数、断言清单与总判定
//
// 用法：go run ./cmd/evidence [--out artifacts]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"gosvc/internal/rollout"
)

type claimCheck struct {
	ID     string `json:"id"`
	Desc   string `json:"desc"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

type evidenceRunFile struct {
	GeneratedAt string         `json:"generated_at"`
	GoVersion   string         `json:"go_version"`
	OutDir      string         `json:"out_dir"`
	Params      rollout.Params `json:"params"`
	ClaimChecks []claimCheck   `json:"claim_checks"`
	AllPassed   bool           `json:"all_passed"`
	Artifacts   []string       `json:"artifacts"`
}

func main() {
	out := flag.String("out", "artifacts", "产物输出目录")
	flag.Parse()

	if err := os.MkdirAll(*out, 0o755); err != nil {
		fatal("创建输出目录失败: %v", err)
	}

	bench := rollout.RunBench()
	if err := rollout.VerifyDecisionTable(); err != nil {
		fatal("判定表结构自检失败: %v", err)
	}
	records := rollout.BuildReleaseRecords(bench)
	rep := rollout.Reconcile(bench.Groups, records, rollout.DefaultThresholdPct)

	// ---- 写确定性产物 ----
	mustWriteJSON(filepath.Join(*out, "startup-groups.json"), bench)
	mustWriteJSON(filepath.Join(*out, "release-records.json"), rollout.ReleaseRecordsFile{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Records:     records,
	})
	mustWriteJSON(filepath.Join(*out, "reconciliation.json"), rep)
	mustWriteFile(filepath.Join(*out, "reconciliation.md"), []byte(rollout.RenderMarkdown(rep)))

	// ---- 真实时钟：三态轨迹（50ms / 200ms 超时）----
	trace50 := runHealthTrace(50 * time.Millisecond)
	trace200 := runHealthTrace(200 * time.Millisecond)
	mustWriteJSON(filepath.Join(*out, "health-state-trace.json"), map[string]any{
		"dep_profile":   "db=160ms, cache=90ms, mq=40ms（真实时钟模拟连接延迟）",
		"timeout_50ms":  trace50,
		"timeout_200ms": trace200,
	})

	// ---- 真实 HTTP：滚动放流对照 ----
	httpLive := runHTTPLiveProof()
	mustWriteJSON(filepath.Join(*out, "http-rollout-live.json"), httpLive)

	// ---- 断言清单 ----
	checks := buildClaimChecks(bench, rep, trace50, trace200, httpLive)
	allPass := true
	for _, c := range checks {
		if !c.Pass {
			allPass = false
		}
	}
	run := evidenceRunFile{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		GoVersion:   runtime.Version(),
		OutDir:      *out,
		Params:      bench.Params,
		ClaimChecks: checks,
		AllPassed:   allPass,
		Artifacts: []string{
			"startup-groups.json", "release-records.json", "reconciliation.json",
			"reconciliation.md", "health-state-trace.json", "http-rollout-live.json",
			"READINESS-REPORT.md（人工撰写的结论文档）",
		},
	}
	mustWriteJSON(filepath.Join(*out, "evidence-run.json"), run)

	// ---- 控制台摘要 ----
	printSummary(bench, rep, trace50, trace200, httpLive, checks)
	if !allPass {
		os.Exit(1)
	}
	fmt.Println("\n[evidence] 全部断言通过，产物已写入", *out)
}

func buildClaimChecks(b *rollout.Bench, rep *rollout.ReconcileReport, t50, t200 *healthTraceFile, h *httpLiveFile) []claimCheck {
	var cs []claimCheck

	cs = append(cs, claimCheck{
		ID:   "C01-decision-table-3-states",
		Desc: "判定表恰好三段：unknown / ready / unhealthy，Unknown 独立成行",
		Pass: len(b.DecisionTable) == 3,
	})

	// C02：四组头条（旧 /health 恒 ok / Unknown 当就绪的确定性回放）错误率阶梯与阈值判定
	var rates []float64
	flagged := []string{}
	for _, gb := range b.Groups {
		rates = append(rates, gb.Headline.ErrorRatePct)
		if gb.Headline.ErrorRatePct > rollout.DefaultThresholdPct {
			flagged = append(flagged, gb.Group.ID)
		}
	}
	wantFlagged := []string{"G2", "G3", "G4"}
	c02 := fmt.Sprintf("四组错误率 %v；超标组 %v（期望 %v）", rates, flagged, wantFlagged)
	cs = append(cs, claimCheck{ID: "C02-four-groups-threshold", Desc: "四组启动耗时错误率：G1≤1%，G2/G3/G4>1%", Pass: eqStrings(flagged, wantFlagged), Detail: c02})

	// C03：正确三段策略下所有组、两种超时错误率为 0
	zeroCorrect := true
	var detail []string
	for _, gb := range b.Groups {
		if gb.Correct50.ErrorRatePct != 0 || gb.Correct200.ErrorRatePct != 0 ||
			gb.PessimisticTraffic200.ErrorRatePct != 0 {
			zeroCorrect = false
		}
		detail = append(detail, fmt.Sprintf("%s: correct50=%.2f correct200=%.2f", gb.Group.ID, gb.Correct50.ErrorRatePct, gb.Correct200.ErrorRatePct))
	}
	cs = append(cs, claimCheck{ID: "C03-three-state-zero-errors", Desc: "三段正确判定（Unknown 挂起、仅 Ready 放流）下四组两超时错误率全为 0", Pass: zeroCorrect, Detail: join(detail, "; ")})

	// C04：Unknown 当就绪时，每组 Unknown 窗口都有被误放且必败的请求
	optOK := true
	var optDetail []string
	for _, gb := range b.Groups {
		o := gb.Optimistic200
		if o.FailedRequests == 0 || o.WrongWindowRequests == 0 {
			optOK = false
		}
		optDetail = append(optDetail, fmt.Sprintf("%s: unknown窗口=%dms 误放=%d 失败=%d 错误率=%.2f%%",
			gb.Group.ID, o.UnknownWindowMS, o.WrongWindowRequests, o.FailedRequests, o.ErrorRatePct))
	}
	cs = append(cs, claimCheck{ID: "C04-unknown-as-ready-misroutes", Desc: "把 Unknown 当 Ready：四组启动窗均有请求被错放并产生 503", Pass: optOK, Detail: join(optDetail, "; ")})

	// C05：Unknown 当 Unhealthy + fail-fast 闸门：8 次尝试全部死于 Unknown，永不 Ready
	gateOK := true
	var gateDetail []string
	for _, gb := range b.Groups {
		g := gb.GateFailFast
		allUnknown := true
		for _, a := range g.Attempts {
			if a.ObservedState != "unknown" {
				allUnknown = false
			}
		}
		if g.RolloutCompleted || g.EverReachedReady || g.KilledDuringUnknown != g.MaxAttempts || !allUnknown {
			gateOK = false
		}
		gateDetail = append(gateDetail, fmt.Sprintf("%s: %d/%d 次死于Unknown completed=%v ready=%v",
			gb.Group.ID, g.KilledDuringUnknown, g.MaxAttempts, g.RolloutCompleted, g.EverReachedReady))
	}
	cs = append(cs, claimCheck{ID: "C05-unknown-as-unhealthy-deadlock", Desc: "把 Unknown 当 Unhealthy 并 fail-fast：每次尝试都在首轮完成前被杀，实例永远起不来", Pass: gateOK, Detail: join(gateDetail, "; ")})

	// C06：核对一致
	cs = append(cs, claimCheck{
		ID:   "C06-reconcile-consistent",
		Desc: "四组重放错误率与发布记录核对，偏差 ≤0.1pp，超标组与阈值判定一致",
		Pass: rep.Reconciled && eqStrings(flagged, func() []string {
			f := []string{}
			for _, r := range rep.Flagged {
				f = append(f, r.GroupID)
			}
			return f
		}()),
		Detail: fmt.Sprintf("maxDelta=%.2fpp rows=%d flagged=%d", rep.MaxAbsDeltaPP, len(rep.Rows), len(rep.Flagged)),
	})

	// C07：真实时钟轨迹
	cs = append(cs, claimCheck{
		ID:   "C07-live-trace-unknown-first",
		Desc: "真实时钟下 Tracker 初态为 unknown，且轨迹中可观测到 unknown 段后才转 ready",
		Pass: t50.InitialState == "unknown" && t200.InitialState == "unknown" && t50.UnknownObserved && t200.UnknownObserved && t50.ReachedReady && t200.ReachedReady,
		Detail: fmt.Sprintf("50ms: initial=%s rounds=%d ready@%dms(首轮state=%s); 200ms: initial=%s rounds=%d ready@%dms(首轮state=%s)",
			t50.InitialState, len(t50.Rounds), t50.ReadyAtMS, firstRoundState(t50),
			t200.InitialState, len(t200.Rounds), t200.ReadyAtMS, firstRoundState(t200)),
	})
	cs = append(cs, claimCheck{
		ID:     "C08-live-timeout-contrast",
		Desc:   "50ms 超时首轮出现 timeout 并多轮恢复；200ms 超时首轮三项全过直接 Ready",
		Pass:   traceHasTimeout(t50) && firstRoundState(t200) == "ready",
		Detail: fmt.Sprintf("50ms 轮次明细: %s; 200ms 首轮: %s", roundCheckSummary(t50), roundCheckSummary(t200)),
	})

	// C09/C10：真实 HTTP 对照
	cs = append(cs, claimCheck{
		ID:   "C09-http-optimistic-503",
		Desc: "真实 HTTP：Unknown 当就绪立即放流，启动窗内大量 503 dependency_not_ready",
		Pass: h.Optimistic.Failed503 >= 20 && h.Optimistic.StatusCounts[200] > 0,
		Detail: fmt.Sprintf("optimistic: requests=%d 503=%d 200=%d rate=%.2f%% readyWait(正确组)=%dms",
			h.Optimistic.Requests, h.Optimistic.Failed503, h.Optimistic.StatusCounts[200], h.Optimistic.ErrorRatePct, h.Correct.ReadyWaitMS),
	})
	cs = append(cs, claimCheck{
		ID:   "C10-http-correct-zero-errors",
		Desc: "真实 HTTP：三段正确策略轮询 /readyz 到 ready 后再放同样流量，零 503",
		Pass: h.Correct.Failed503 == 0 && h.Correct.StatusCounts[200] == h.Correct.Requests,
		Detail: fmt.Sprintf("correct: requests=%d 503=%d 200=%d ready_wait=%dms",
			h.Correct.Requests, h.Correct.Failed503, h.Correct.StatusCounts[200], h.Correct.ReadyWaitMS),
	})
	return cs
}

func printSummary(b *rollout.Bench, rep *rollout.ReconcileReport, t50, t200 *healthTraceFile, h *httpLiveFile, cs []claimCheck) {
	fmt.Println("\n================ 四组启动耗时 × 发布记录核对 ================")
	fmt.Printf("%-4s %-12s %8s | %-10s %-10s %-10s | %s\n", "组", "名称", "耗时ms", "重放错误率", "记录错误率", "Δpp", "判定")
	for _, r := range rep.Rows {
		flag := ""
		if r.Flagged {
			flag = "超1%"
		}
		fmt.Printf("%-4s %-12s %8d | %9.2f%% %9.2f%% %+9.2f | %s\n",
			r.GroupID, r.GroupName, r.StartupMS, r.ReplayRatePct, r.RecordRatePct, r.DeltaPP, flag)
	}
	fmt.Printf("\n真实时钟轨迹：50ms  -> 初态 %s，%d 轮后 Ready@%dms，首轮状态 %s\n",
		t50.InitialState, len(t50.Rounds), t50.ReadyAtMS, firstRoundState(t50))
	fmt.Printf("             200ms -> 初态 %s，%d 轮后 Ready@%dms，首轮状态 %s\n",
		t200.InitialState, len(t200.Rounds), t200.ReadyAtMS, firstRoundState(t200))
	fmt.Printf("真实 HTTP 对照：乐观放流 503=%d/%d (%.2f%%)；正确三段 503=%d/%d（等待 Ready %dms）\n",
		h.Optimistic.Failed503, h.Optimistic.Requests, h.Optimistic.ErrorRatePct,
		h.Correct.Failed503, h.Correct.Requests, h.Correct.ReadyWaitMS)
	fmt.Println("\n================ 断言 ================")
	for _, c := range cs {
		mark := "PASS"
		if !c.Pass {
			mark = "FAIL"
		}
		fmt.Printf("[%s] %s — %s\n", mark, c.ID, c.Desc)
		if !c.Pass {
			fmt.Printf("       detail: %s\n", c.Detail)
		}
	}
}

func mustWriteJSON(path string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fatal("序列化 %s 失败: %v", path, err)
	}
	mustWriteFile(path, b)
}

func mustWriteFile(path string, b []byte) {
	if err := os.WriteFile(path, b, 0o644); err != nil {
		fatal("写 %s 失败: %v", path, err)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "evidence: "+format+"\n", args...)
	os.Exit(2)
}

func eqStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func join(xs []string, sep string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += sep + "; "
		}
		out += x
	}
	return out
}
