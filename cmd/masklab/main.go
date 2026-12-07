// masklab 是分级脱敏改造的可运行核对工具：
//
//	go run ./cmd/masklab sim       两版脱敏 × 角色的排查对照（默认画像，失败率标定 30%）
//	go run ./cmd/masklab leak      保留字段后的信息泄露风险条数核对
//	go run ./cmd/masklab evidence  生成 artifacts/mask-evidence/ 下的报告与证据文件
//
// 全部基于固定种子的确定性仿真，输出可复现、可留档。
package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"gosvc/internal/audit"
)

const evidenceDir = "artifacts/mask-evidence"

func main() {
	cmd := "sim"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "sim":
		runSim()
	case "leak":
		runLeak()
	case "evidence":
		runEvidence()
	default:
		fail("用法：masklab [sim|leak|evidence]")
	}
}

func runSim() {
	rep, _ := audit.Compare(audit.DefaultSimConfig())
	printSim(rep)
}

func runLeak() {
	_, w := audit.Compare(audit.DefaultSimConfig())
	la := audit.RunLeakAudit(w)
	fmt.Println("泄露风险核对（固定种子画像）")
	printLeakTable(la)
	if la.CS.RiskCount != 0 || la.Auditor.RiskCount != 0 {
		fmt.Fprintf(os.Stderr, "警告：分级视图仍有 %d/%d 条风险\n", la.CS.RiskCount, la.Auditor.RiskCount)
		os.Exit(1)
	}
	fmt.Println("分级策略两角色视图越权明文风险均为 0。")
}

func runEvidence() {
	rep, w := audit.Compare(audit.DefaultSimConfig())
	la := audit.RunLeakAudit(w)
	if err := os.MkdirAll(evidenceDir, 0o755); err != nil {
		fail(err.Error())
	}

	md := audit.RenderReportMD(rep, w, la)
	mustWrite(filepath.Join(evidenceDir, "report.md"), []byte(md))

	bundle := struct {
		Report *audit.ComparisonReport `json:"comparison"`
		Leak   audit.LeakAudit         `json:"leak"`
	}{Report: rep, Leak: la}
	writeJSON(filepath.Join(evidenceDir, "report.json"), bundle)
	writeJSON(filepath.Join(evidenceDir, "leak.json"), la)

	writeCaseCSV(filepath.Join(evidenceDir, "comparison_cases.csv"), rep)
	writeViewsJSONL(filepath.Join(evidenceDir, "cs_views.jsonl"), w, audit.RoleCS)
	writeViewsJSONL(filepath.Join(evidenceDir, "auditor_views.jsonl"), w, audit.RoleAuditor)
	writeFindingsCSV(filepath.Join(evidenceDir, "leak_findings.csv"), la)

	printSim(rep)
	printLeakTable(la)
	fmt.Printf("\n证据已写入 %s/：\n", evidenceDir)
	for _, name := range []string{
		"report.md", "report.json", "leak.json", "comparison_cases.csv",
		"cs_views.jsonl", "auditor_views.jsonl", "leak_findings.csv",
	} {
		p := filepath.Join(evidenceDir, name)
		if st, err := os.Stat(p); err == nil {
			fmt.Printf("  %s (%d bytes)\n", p, st.Size())
		}
	}
}

func printSim(rep *audit.ComparisonReport) {
	fmt.Println("=== 审计脱敏两版对照（确定性仿真）===")
	fmt.Printf("画像：%d 实体 / %d 事务行 / %d 工单；纯订单号入口 %d 张（%.1f%%，标定线上观测三成）\n",
		rep.Entities, rep.Rows, rep.Cases, rep.OrderOnlyCases,
		100*float64(rep.OrderOnlyCases)/float64(rep.Cases))
	fmt.Printf("订单后四位碰撞尾号数：%d\n\n", rep.TailCollisions)
	printStat("A 全量脱敏（旧规则，不分等级/角色）", rep.UniformCS)
	printStat("B1 分级脱敏 · 客服", rep.TieredCS)
	printStat("B2 分级脱敏 · 审计", rep.TieredAuditor)
	fmt.Printf("\n序号回溯：%d/%d 条实体链 seq 连续且严格递增（共 %d 行）；旧版无实体序号，0 条可定序\n",
		rep.Seq.ChainsOK, rep.Seq.ChainsTotal, rep.Seq.RowsTotal)
}

func printStat(title string, st audit.VersionStat) {
	fmt.Printf("%s\n", title)
	fmt.Printf("  排查成功 %d/%d，失败 %d，失败率 %.2f%%；仅靠审计面可关联 %d/%d\n",
		st.Resolved, st.Total, st.Failed, st.FailureRate*100, st.AuditSurfaceReachable, st.Total)
	if len(st.FailByArchetype) > 0 {
		fmt.Printf("  失败画像：")
		for k, v := range st.FailByArchetype {
			fmt.Printf("%s=%d ", k, v)
		}
		fmt.Println()
	}
}

func printLeakTable(la audit.LeakAudit) {
	rows := []struct {
		name string
		r    audit.LeakReport
	}{
		{"分级·客服", la.CS},
		{"分级·审计", la.Auditor},
		{"全量", la.Uniform},
		{"反事实·客服保留全文ID", la.KeepFullIDsCS},
		{"反事实·完全不脱敏", la.RawPlain},
	}
	fmt.Printf("%-28s %8s %8s %12s %12s %10s\n",
		"场景", "行数", "单元格", "风险条数", "受控尾号", "授权明文")
	for _, x := range rows {
		fmt.Printf("%-28s %8d %8d %12d %12d %10d\n",
			x.name, x.r.Rows, x.r.Cells, x.r.RiskCount, x.r.ControlledTailCells, x.r.AuthorizedPlainCells)
	}
}

func writeCaseCSV(path string, rep *audit.ComparisonReport) {
	f, err := os.Create(path)
	if err != nil {
		fail(err.Error())
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{
		"index", "ticket_id", "order_id", "archetype",
		"uniform_resolved", "uniform_match", "uniform_detail",
		"cs_resolved", "cs_match", "cs_detail",
		"auditor_resolved", "auditor_match", "auditor_detail",
	})
	us := audit.SortedCaseResults(rep.UniformCS.Results)
	cs := audit.SortedCaseResults(rep.TieredCS.Results)
	au := audit.SortedCaseResults(rep.TieredAuditor.Results)
	for i := range us {
		u, c, a := us[i], cs[i], au[i]
		_ = w.Write([]string{
			fmt.Sprintf("%d", u.Index), u.TicketID, u.OrderID, u.Archetype,
			fmt.Sprintf("%v", u.Resolved), u.Match, u.Detail,
			fmt.Sprintf("%v", c.Resolved), c.Match, c.Detail,
			fmt.Sprintf("%v", a.Resolved), a.Match, a.Detail,
		})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		fail(err.Error())
	}
}

func writeViewsJSONL(path string, w *audit.World, role audit.Role) {
	f, err := os.Create(path)
	if err != nil {
		fail(err.Error())
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, r := range w.Rows {
		rec := map[string]any{"event_id": r.EventID, "role": string(role), "view": r.RenderMap(role)}
		if err := enc.Encode(rec); err != nil {
			fail(err.Error())
		}
	}
}

func writeFindingsCSV(path string, la audit.LeakAudit) {
	f, err := os.Create(path)
	if err != nil {
		fail(err.Error())
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"scenario", "row_index", "ref", "field", "level", "severity", "kind", "detail"})
	scenarios := []struct {
		name string
		r    audit.LeakReport
	}{
		{"cs_tiered", la.CS}, {"auditor_tiered", la.Auditor}, {"uniform", la.Uniform},
		{"cs_keep_full_ids", la.KeepFullIDsCS}, {"raw_plain", la.RawPlain},
	}
	for _, s := range scenarios {
		for _, fd := range s.r.Findings {
			_ = w.Write([]string{
				s.name, fmt.Sprintf("%d", fd.RowIndex), fd.Ref, fd.Field,
				fmt.Sprintf("%d", fd.Level), fd.Severity, fd.Kind, fd.Detail,
			})
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		fail(err.Error())
	}
}

func writeJSON(path string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fail(err.Error())
	}
	mustWrite(path, append(b, '\n'))
}

func mustWrite(path string, b []byte) {
	if err := os.WriteFile(path, b, 0o644); err != nil {
		fail(err.Error())
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "masklab:", msg)
	os.Exit(1)
}
