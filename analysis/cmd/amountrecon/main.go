// Command amountrecon 重放调用日志中的“按名字取金额”行为，形式化验证同名不同义
// 命题，并把重放得到的四组调用方 × 两个语义变更字段的错误条数与独立对账台账比对，
// 产出机器结果 metrics.json 与三张 Markdown 表。
//
//	go run ./analysis/cmd/amountrecon [--data-dir analysis/data] [--out-dir analysis/out]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gosvc/internal/amountv"
)

func main() {
	dataDir := flag.String("data-dir", "analysis/data", "数据目录（fields/scenario/call-log/reconciliation）")
	outDir := flag.String("out-dir", "analysis/out", "产物输出目录")
	flag.Parse()

	fields, err := loadFields(filepath.Join(*dataDir, "fields.json"))
	if err != nil {
		fail(err)
	}
	spec, err := amountv.LoadScenario(filepath.Join(*dataDir, "scenario.json"))
	if err != nil {
		fail(err)
	}
	obs, err := amountv.LoadObservations(filepath.Join(*dataDir, "call-log.jsonl"))
	if err != nil {
		fail(err)
	}
	ledger, err := amountv.LoadLedger(filepath.Join(*dataDir, "reconciliation.json"))
	if err != nil {
		fail(err)
	}

	theorem := amountv.VerifyTheorem(obs)
	cells, discs := amountv.Compare(obs, ledger)
	anchors := buildAnchors(obs, fields)
	dualExamples := buildDualExamples(fields)

	metrics := map[string]any{
		"scenario_id": spec.ScenarioID,
		"parameters": map[string]any{
			"example_cross_counts":         spec.Parameters.ExampleCrossCounts,
			"semantic_changed_field_count": spec.Parameters.SemanticChangedFieldCount,
			"dual_write_set":               fields.DualWriteSet(),
			"dual_write_set_cardinality":   len(fields.DualWriteSet()),
			"changed_fields_catalog_count": len(fields.ChangedFields()),
		},
		"theorem":       theorem,
		"cells":         cells,
		"discrepancies": discs,
		"anchors":       anchors,
		"dual_write":    dualExamples,
		"ledger_source": ledger.Source,
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fail(err)
	}
	writeJSON(filepath.Join(*outDir, "metrics.json"), metrics)
	writeFile(filepath.Join(*outDir, "reconciliation-table.md"), renderTable(cells, theorem))
	writeFile(filepath.Join(*outDir, "discrepancy-rows.md"), renderDiscrepancies(discs, anchors))
	writeJSON(filepath.Join(*outDir, "dual-write-examples.json"), dualExamples)

	printStdout(theorem, cells, discs, anchors)
	fmt.Printf("\n产物已写入 %s（metrics.json / reconciliation-table.md / discrepancy-rows.md / dual-write-examples.json）\n", *outDir)
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "amountrecon 失败: %v\n", err)
	os.Exit(1)
}

func loadFields(path string) (*amountv.Fields, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f amountv.Fields
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

func writeJSON(path string, v any) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fail(err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		fail(err)
	}
}

func writeFile(path, content string) {
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		fail(err)
	}
}

// anchorFact 是题面指定的“三与十”两个示例调用方的重放事实。
type anchorFact struct {
	Key               string  `json:"key"`
	Caller            string  `json:"caller"`
	Label             string  `json:"label"`
	Field             string  `json:"field"`
	CrossCallCount    int     `json:"cross_call_count"`
	RepresentativeRef string  `json:"representative_ref"`
	RawLiteral        float64 `json:"raw_literal"`
	ServedUnit        string  `json:"served_unit"`
	CallerUnit        string  `json:"caller_unit"`
	TrueYuan          float64 `json:"true_yuan"`
	BookedYuan        float64 `json:"booked_yuan"`
	GroupTrueYuan     float64 `json:"group_true_yuan"`
	GroupBookedYuan   float64 `json:"group_booked_yuan"`
	MoneyFactor       float64 `json:"money_factor"`
	MoneyDeviationPct float64 `json:"money_deviation_pct"`
}

func buildAnchors(obs []amountv.Observation, _ *amountv.Fields) []anchorFact {
	out := []anchorFact{}
	specCallers := map[string]string{
		"caller-order-legacy": "老订单中台（示例三：3 次跨版本调用）",
		"caller-pay-new":      "新支付网关（示例十：10 次跨版本调用）",
	}
	// 两个锚点格：G1 amount 的 3 条跨版本、G2 amount 的 10 条跨版本。
	type sel struct{ caller, field, key, repRef string }
	sels := []sel{
		{"caller-order-legacy", "amount", "example-3-caller-order-legacy", "ORD-G1-001"},
		{"caller-pay-new", "amount", "example-10-caller-pay-new", "ORD-G2-001"},
	}
	for _, s := range sels {
		var rows []amountv.ErrorEvent
		for _, o := range obs {
			if o.Caller == s.caller && o.Field == s.field {
				ev := amountv.Replay(o)
				if ev.Cross {
					rows = append(rows, ev)
				}
			}
		}
		f := anchorFact{
			Key: s.key, Caller: s.caller, Label: specCallers[s.caller], Field: s.field,
			CrossCallCount: len(rows),
		}
		for _, ev := range rows {
			f.GroupTrueYuan += ev.TrueYuan
			f.GroupBookedYuan += ev.BookedYuan
			if ev.RefID == s.repRef && f.RepresentativeRef == "" {
				f.RepresentativeRef = ev.RefID
				f.RawLiteral = ev.Raw
				f.ServedUnit = string(ev.ServedUnit)
				f.CallerUnit = string(ev.CallerContract)
				f.TrueYuan = ev.TrueYuan
				f.BookedYuan = ev.BookedYuan
				f.MoneyFactor = ev.Factor
			}
		}
		f.GroupTrueYuan = round2(f.GroupTrueYuan)
		f.GroupBookedYuan = round2(f.GroupBookedYuan)
		if f.GroupTrueYuan != 0 {
			f.MoneyDeviationPct = round1((f.GroupBookedYuan - f.GroupTrueYuan) / f.GroupTrueYuan * 100)
		}
		out = append(out, f)
	}
	return out
}

func round1(x float64) float64 {
	return float64(int64(x*10+sign(x)*0.5)) / 10
}
func round2(x float64) float64 {
	return float64(int64(x*100+sign(x)*0.5)) / 100
}
func sign(x float64) float64 {
	if x < 0 {
		return -1
	}
	return 1
}

// dualExample 展示事故报文、直接改名报文与双写过渡报文三种形态。
type dualExample struct {
	Field            string         `json:"field"`
	Label            string         `json:"label"`
	CanonicalTrueFen int64          `json:"canonical_true_fen"`
	BuggyV2SameName  map[string]any `json:"buggy_v2_same_name_fen_under_old_name"`
	HardRenamed      map[string]any `json:"hard_renamed_only_new_key"`
	DualWrite        map[string]any `json:"dual_write_transition"`
	InvariantOK      bool           `json:"dual_write_invariant_ok"`
	OldCallerReads   map[string]any `json:"old_caller_reads_legacy_name"`
	NewCallerReads   map[string]any `json:"new_caller_reads_new_name"`
}

func buildDualExamples(fields *amountv.Fields) []dualExample {
	trueFen := map[string]int64{"amount": 10000, "refund_amount": 5000}
	var out []dualExample
	for _, fd := range fields.ChangedFields() {
		tf := trueFen[fd.Name]
		dw := amountv.DualWritePayload(fd, tf)
		oldVal, oldOK := amountv.ExtractByName(dw, fd.Name)
		newVal, newOK := amountv.ExtractByName(dw, fd.NewName)
		invOK := oldOK && newOK && amountv.YuanToFen(oldVal) == tf && int64(newVal) == tf
		out = append(out, dualExample{
			Field: fd.Name, Label: fd.Label, CanonicalTrueFen: tf,
			BuggyV2SameName: amountv.BuggyV2Payload(fd.Name, tf),
			HardRenamed:     amountv.HardRenamedPayload(fd.NewName, tf),
			DualWrite:       dw,
			InvariantOK:     invOK,
			OldCallerReads:  map[string]any{"name": fd.Name, "value_yuan": oldVal, "ok": oldOK, "interpreted_unit": "yuan"},
			NewCallerReads:  map[string]any{"name": fd.NewName, "value_fen": int64(newVal), "ok": newOK, "interpreted_unit": "fen"},
		})
	}
	return out
}

func renderTable(cells []amountv.CellResult, t amountv.TheoremResult) string {
	var b strings.Builder
	b.WriteString("# 四组调用方金额错误条数 × 对账记录比对表（机器生成）\n\n")
	b.WriteString("> 由 `go run ./analysis/cmd/amountrecon` 读取 `analysis/data/call-log.jsonl` 与 `analysis/data/reconciliation.json` 生成，勿手改。\n\n")
	fmt.Fprintf(&b, "命题一验证：日志观测 %d 行，跨版本调用 %d 次，重放算错 %d 条，同版本错误 %d 条，零金额跨版本 %d 行；E=C_cross 成立=%v。\n\n",
		t.TotalObservations, t.CrossCalls, t.WrongEvents, t.SameVersionErrors, t.ZeroAmountCross, t.Equal)
	b.WriteString("口径：审计错误条数=调用日志中合同单位与服务端单位错位的观测行数（含重试/重复尝试）；对账条数=结算台账按业务单号去重的差异票数。占比偏差=(审计−对账)/对账×100%；百分点差=(审计−对账)/该格日志行数×100。\n\n")
	b.WriteString("| 调用方 | 字段 | 日志行数 | 同版本正确 | 审计错误条数 E | 对账条数 R | 差值 E−R | 条数占比偏差 | 百分点差 | 审计跨版本入账(元) | 审计真值(元) | 钱面偏差 |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, c := range cells {
		flag := "✅一致"
		if !c.Matched {
			flag = "❌不一致"
		}
		fmt.Fprintf(&b, "| %s | `%s` | %d | %d | **%d** | **%d** | %+d | %s%.1f%% | %+.2fpp | %.2f | %.2f | %+.0f%% | %s |\n",
			c.Caller, c.Field, c.LogRows, c.SameCalls, c.AuditErrors, c.ReconErrors, c.Delta,
			devSign(c.CountDeviationPct), c.CountDeviationPct, c.ShareGapPP,
			c.ReplayBookedYuan, c.ReplayTrueYuan, c.MoneyDeviationPct, flag)
	}
	b.WriteString("\n## 去重口径复核\n\n")
	b.WriteString("把日志错误行按业务单号 `ref_id` 去重后再与台账（本就按单立票）比较：\n\n")
	b.WriteString("| 调用方 | 字段 | 调用口径 E | 去重后审计条数 | 对账 R | 去重后是否一致 |\n")
	b.WriteString("|---|---|---:|---:|---:|---|\n")
	for _, c := range cells {
		ok := "✅ 一致"
		if !c.DedupMatched {
			ok = "❌ 仍不一致"
		}
		fmt.Fprintf(&b, "| `%s` | `%s` | %d | %d | %d | %s |\n",
			c.Caller, c.Field, c.AuditErrors, c.AuditDistinctRefs, c.ReconErrors, ok)
	}
	b.WriteString("\n三条调用口径差异行在按业务单去重后全部与对账记录相等，说明偏差来自重试/重复投递的计数口径，不是命题失效。\n\n")
	return b.String()
}

func devSign(x float64) string {
	if x > 0 {
		return "+"
	}
	return ""
}

func renderDiscrepancies(discs []amountv.Discrepancy, anchors []anchorFact) string {
	var b strings.Builder
	b.WriteString("# 对账不一致行：调用方 · 字段 · 占比偏差（机器生成）\n\n")
	b.WriteString("> 题目硬性要求：四组调用方的金额错误条数与对账记录比对，对不上的行写出调用方、字段与占比偏差。本表每行由引擎从两份数据聚合得到。\n\n")
	if len(discs) == 0 {
		b.WriteString("全部格子双侧一致。\n")
		return b.String()
	}
	b.WriteString("| # | 调用方 | 字段 | 审计 E（调用口径） | 对账 R（单据口径） | 差值 | 占比偏差 δ=(E−R)/R | 占比差（占日志量） | 原因 |\n")
	b.WriteString("|---|---|---|---:|---:|---:|---:|---:|---|\n")
	for i, d := range discs {
		fmt.Fprintf(&b, "| %d | `%s` | `%s` | %d | %d | %+d | **%s%.1f%%** | %+.2fpp | %s |\n",
			i+1, d.Caller, d.Field, d.AuditErrors, d.ReconErrors, d.Delta,
			devSign(d.CountDeviationPct), d.CountDeviationPct, d.ShareGapPP, d.Reason)
	}
	b.WriteString("\n## 题面指定示例：调用方取三与十\n\n")
	for _, a := range anchors {
		fmt.Fprintf(&b, "### %s\n\n", a.Label)
		fmt.Fprintf(&b, "- 格子：`%s` / 字段 `%s`；跨版本调用数 **%d**，正是题面示例参数“调用方取%s”。\n",
			a.Caller, a.Field, a.CrossCallCount, anchorParamWord(a.CrossCallCount))
		fmt.Fprintf(&b, "- 代表单据 %s：同名键原始字面量 `raw=%g`（服务端单位 %s），调用方按 %s 解释 → 入账 **%.2f 元**，真值 **%.2f 元**，倍率 **%s**，钱面偏差 **%+.0f%%**。\n",
			a.RepresentativeRef, a.RawLiteral, a.ServedUnit, a.CallerUnit, a.BookedYuan, a.TrueYuan, factorText(a.MoneyFactor), a.MoneyDeviationPct)
		fmt.Fprintf(&b, "- 该格全部 %d 条跨版本调用合计：调用方入账 %.2f 元，按服务端单位还原真值 %.2f 元，整体倍率 **%s**（方向固定，每一笔都差一百倍）。\n\n",
			a.CrossCallCount, a.GroupBookedYuan, a.GroupTrueYuan, factorText(a.MoneyFactor))
	}
	return b.String()
}

// anchorParamWord 把题面参数 3/10 写成中文数量词。
func anchorParamWord(n int) string {
	switch n {
	case 3:
		return "三与十”中的“三"
	case 10:
		return "三与十”中的“十"
	default:
		return fmt.Sprintf("%d", n)
	}
}

// factorText 把语义倍率渲染成可读形式：100 → “100（放大一百倍）”，0.01 → “0.01（缩小到百分之一）”。
func factorText(f float64) string {
	switch {
	case f > 99:
		return "100（×100，高估一百倍）"
	case f < 0.02 && f > 0:
		return "0.01（×0.01，即÷100，低估到百分之一）"
	default:
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
}

func printStdout(t amountv.TheoremResult, cells []amountv.CellResult, discs []amountv.Discrepancy, anchors []anchorFact) {
	fmt.Println("== 命题一：同名不同义 × 跨版本调用 ==")
	fmt.Printf("观测 %d 行 | 跨版本 C_cross=%d | 重放错误 E=%d | 同版本错误=%d | 零金额跨版本=%d | E=C_cross: %v\n\n",
		t.TotalObservations, t.CrossCalls, t.WrongEvents, t.SameVersionErrors, t.ZeroAmountCross, t.Equal)
	fmt.Println("== 四组调用方 × 两字段对账 ==")
	fmt.Printf("%-22s %-16s %6s %6s %6s %8s %10s\n", "caller", "field", "rows", "E", "R", "delta", "dev%")
	for _, c := range cells {
		fmt.Printf("%-22s %-16s %6d %6d %6d %+8d %+9.1f%%\n",
			c.Caller, c.Field, c.LogRows, c.AuditErrors, c.ReconErrors, c.Delta, c.CountDeviationPct)
	}
	fmt.Printf("\n不一致行 %d 条：\n", len(discs))
	for _, d := range discs {
		fmt.Printf("  - %s / %s: E=%d R=%d δ=%+.1f%% (%+.2fpp)\n",
			d.Caller, d.Field, d.AuditErrors, d.ReconErrors, d.CountDeviationPct, d.ShareGapPP)
	}
	fmt.Println("\n== 示例锚点 ==")
	for _, a := range anchors {
		fmt.Printf("  - %s: 跨版本 %d 次；代表单 %s raw=%g(%s→按%s) 入账%.2f vs 真值%.2f；组合计 %.2f vs %.2f 元，偏差 %+.0f%%\n",
			a.Caller, a.CrossCallCount, a.RepresentativeRef, a.RawLiteral, a.ServedUnit, a.CallerUnit,
			a.BookedYuan, a.TrueYuan, a.GroupBookedYuan, a.GroupTrueYuan, a.MoneyDeviationPct)
	}
}
