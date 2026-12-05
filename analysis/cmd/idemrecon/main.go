// Command idemrecon 是幂等键分析的对账引擎：
//
//  1. 用仓库真实 api.App + internal/idem.Store 跑“毫秒时间戳键”主运行
//     （四组各 1000 个连点会话），把实际创建的订单写成
//     analysis/data/order-log-timestamp-ms.jsonl，并独立读回聚簇对账；
//
//  2. 跑四条业务键规则 × 四组的矩阵，验证业务单号/提交令牌/内容指纹/购物车号
//     都能把同一会话的第二次点击吸收为缓存命中；
//
//  3. 用独立 Store 逐对跑“秒级时间戳键”实验，验证失效比例公式
//     Q = ∫ min(δ/r,1) dF(δ) 与有限 1000 客户队列的占比偏差；
//
//  4. 产出 metrics.json 与四张 Markdown 表、duplicate-events.jsonl。
//
//     go run ./analysis/cmd/idemrecon [--data-dir analysis/data] [--out-dir analysis/out]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gosvc/internal/keysrc"
)

const totalCustomers = 4000 // 四组 × 每组题面参数 1000 客户

type anchorFact struct {
	GroupID          string  `json:"group_id"`
	GroupCode        string  `json:"group_code"`
	Label            string  `json:"label"`
	IntervalMS       int64   `json:"interval_ms"`
	Customer         string  `json:"customer_id"`
	T1               string  `json:"t1_utc"`
	T2               string  `json:"t2_utc"`
	LegacyKey1       string  `json:"legacy_key1"`
	LegacyKey2       string  `json:"legacy_key2"`
	OrderID1         string  `json:"order_id_1"`
	OrderID2         string  `json:"order_id_2"`
	CoarseKeySameSec bool    `json:"coarse_second_key_same"`
	CoarseCrossed    bool    `json:"coarse_phase_crossed_boundary"`
	CoarseGroupObs   int     `json:"coarse_group_observed_dup"`
	CoarseGroupQ     float64 `json:"coarse_group_q_formula"`
	CoarseGroupDevPP float64 `json:"coarse_group_deviation_pp"`
	RuleOrderNoHit2  bool    `json:"rule_order_no_second_hit"`
}

type rttRow struct {
	RTTMs                int `json:"rtt_ms"`
	AddedFirstClickDelay int `json:"added_first_submit_delay_ms"`
}

type roundTripFact struct {
	RuleID               string   `json:"rule_id"`
	ExtraRTTPerSession   int      `json:"extra_round_trips_per_session"`
	TotalSessions        int      `json:"total_sessions"`
	NumberFetchCalls     int      `json:"number_fetch_calls"`
	SubmitCalls          int      `json:"submit_calls"`
	TotalCallsInRuleRun  int      `json:"total_calls_in_rule_run"`
	BaselineSubmitCalls  int      `json:"baseline_timestamp_submit_calls"`
	AddedCallsVsBaseline int      `json:"added_calls_vs_baseline"`
	LatencyModel         []rttRow `json:"latency_model"`
	Note                 string   `json:"note"`
}

func main() {
	dataDir := flag.String("data-dir", "analysis/data", "数据目录")
	outDir := flag.String("out-dir", "analysis/out", "产物输出目录")
	flag.Parse()

	sc, err := keysrc.LoadScenario(filepath.Join(*dataDir, "click-scenario.json"))
	if err != nil {
		fail(err)
	}
	pairs, err := keysrc.ReadPairsJSONL(filepath.Join(*dataDir, "click-pairs.jsonl"))
	if err != nil {
		fail(err)
	}
	if len(pairs) != totalCustomers {
		fail(fmt.Errorf("成对会话应为 %d（4 组×1000），实际 %d；请先运行 genclickdata", totalCustomers, len(pairs)))
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fail(err)
	}
	runner := keysrc.NewRunner(sc)

	// ---- 1) 主运行：毫秒时间戳键（题面描述的现状），每组一个全新 App ----
	msSource := keysrc.TimestampMSource(sc)
	msCells := make([]*keysrc.CellResult, 0, len(sc.Groups))
	var msRows []keysrc.OrderLogRow
	msOutcomes := map[string][]keysrc.PairOutcome{}
	for _, g := range sc.Groups {
		gp := keysrc.PairsOfGroup(pairs, g.ID)
		cell, rows, outs, err := runner.RunCell(g, gp, msSource)
		if err != nil {
			fail(err)
		}
		msCells = append(msCells, cell)
		msRows = append(msRows, rows...)
		msOutcomes[g.ID] = outs
	}
	logPath := filepath.Join(*dataDir, "order-log-timestamp-ms.jsonl")
	if err := keysrc.WriteOrderLogJSONL(logPath, msRows); err != nil {
		fail(err)
	}
	reloaded, err := keysrc.ReadOrderLogJSONL(logPath)
	if err != nil {
		fail(err)
	}
	logRecon := keysrc.ReconcileOrderLog(reloaded, sc.Groups)

	// ---- 2) 四条业务键规则 × 四组 ----
	bizSources := keysrc.BusinessSources()
	bizCells := make([]*keysrc.CellResult, 0, len(bizSources)*len(sc.Groups))
	bizOutcomes := map[string]map[string][]keysrc.PairOutcome{}
	for _, src := range bizSources {
		bizOutcomes[src.ID] = map[string][]keysrc.PairOutcome{}
		for _, g := range sc.Groups {
			gp := keysrc.PairsOfGroup(pairs, g.ID)
			cell, _, outs, err := runner.RunCell(g, gp, src)
			if err != nil {
				fail(err)
			}
			bizCells = append(bizCells, cell)
			bizOutcomes[src.ID][g.ID] = outs
		}
	}

	// ---- 3) 秒级粗键逐对公式实验 ----
	coarseSummaries, coarseDetails := keysrc.RunCoarseExperiment(sc, pairs, sc.CoarsePrecisionMS)
	if err := keysrc.WriteJSONL(filepath.Join(*outDir, "coarse-pair-results.jsonl"), coarseDetails); err != nil {
		fail(err)
	}

	// ---- 4) 全量重复事件明细（间隔 + 旧键 + 两单 + 四规则结果 + 组偏差）----
	events := buildDuplicateEvents(sc, pairs, msCells, msOutcomes, bizSources, bizOutcomes)
	if err := keysrc.WriteJSONL(filepath.Join(*outDir, "duplicate-events.jsonl"), events); err != nil {
		fail(err)
	}

	// ---- 5) 题面锚点（200ms / 5s 的第一名客户）与往返成本 ----
	anchors := buildAnchors(sc, pairs, msOutcomes, coarseDetails, bizOutcomes)
	rt := buildRoundTrip(bizCells)

	// ---- 6) 勾稽恒等式 ----
	predDivergedMS := 0
	for _, p := range pairs {
		if keysrc.LegacyTimestampKey(sc.Tenant, p.T1MS, sc.TimestampPrecisionMS) !=
			keysrc.LegacyTimestampKey(sc.Tenant, p.T2MS, sc.TimestampPrecisionMS) {
			predDivergedMS++
		}
	}
	storeDup := 0
	for _, c := range msCells {
		storeDup += c.DuplicateSessions
	}
	logDup := 0
	for _, r := range logRecon {
		logDup += r.DuplicateSessions
	}
	ties := map[string]any{
		"pairs_total":                   len(pairs),
		"predicted_key_diverged_ms":     predDivergedMS,
		"store_duplicate_sessions":      storeDup,
		"log_duplicate_sessions":        logDup,
		"order_log_rows":                len(reloaded),
		"ms_cell_orders_created_sum":    sumInt(msCells, func(c *keysrc.CellResult) int { return c.OrdersCreated }),
		"three_way_tie":                 predDivergedMS == storeDup && storeDup == logDup && logDup == len(pairs),
		"log_rows_equal_orders_created": len(reloaded) == sumInt(msCells, func(c *keysrc.CellResult) int { return c.OrdersCreated }),
	}

	metrics := map[string]any{
		"scenario_id": sc.ScenarioID,
		"parameters": map[string]any{
			"example_intervals_ms":       sc.AnchorIntervalsMS,
			"customers_per_group":        sc.CustomersPerGroup,
			"group_count":                len(sc.Groups),
			"total_sessions":             len(pairs),
			"timestamp_precision_ms":     sc.TimestampPrecisionMS,
			"coarse_precision_ms":        sc.CoarsePrecisionMS,
			"idem_ttl_seconds":           sc.IDemTTLSeconds,
			"rule_count_equals_id_count": len(keysrc.Rules()) == len(keysrc.Catalog),
			"rule_count":                 len(keysrc.Rules()),
		},
		"formula": map[string]any{
			"statement": "P_fail = E[q_r(Delta)] = integral min(delta/r,1) dF(delta); 毫秒键 r=1ms 时 D=[r,infty) 覆盖全部间隔 ⇒ P_fail=1",
			"anchor_q_second": map[string]float64{
				"delta_200ms":  keysrc.KeyDivergenceProbability(200, 1000),
				"delta_5000ms": keysrc.KeyDivergenceProbability(5000, 1000),
			},
		},
		"identifier_catalog": keysrc.Catalog,
		"main_ms_run":        map[string]any{"cells": msCells, "log_reconciliation": logRecon, "log_path": logPath, "ties": ties},
		"coarse_second_run":  map[string]any{"bucket_ms": sc.CoarsePrecisionMS, "groups": coarseSummaries, "detail_path": filepath.Join(*outDir, "coarse-pair-results.jsonl")},
		"business_rule_run":  bizCells,
		"anchors":            anchors,
		"round_trip":         rt,
		"duplicate_events":   map[string]any{"count": len(events), "path": filepath.Join(*outDir, "duplicate-events.jsonl")},
	}
	if err := writeJSON(filepath.Join(*outDir, "metrics.json"), metrics); err != nil {
		fail(err)
	}
	if err := writeFile(filepath.Join(*outDir, "reconciliation-table.md"), renderReconTable(sc, msCells, logRecon, ties)); err != nil {
		fail(err)
	}
	if err := writeFile(filepath.Join(*outDir, "coarse-key-table.md"), renderCoarseTable(sc, coarseSummaries)); err != nil {
		fail(err)
	}
	if err := writeFile(filepath.Join(*outDir, "rule-set-table.md"), renderRuleTable(sc, bizCells)); err != nil {
		fail(err)
	}
	if err := writeFile(filepath.Join(*outDir, "duplicate-rows.md"), renderDuplicateRows(sc, msCells, logRecon, coarseSummaries, anchors, events)); err != nil {
		fail(err)
	}

	printStdout(sc, msCells, logRecon, coarseSummaries, bizCells, ties, anchors)
	fmt.Printf("\n产物已写入 %s（metrics.json / reconciliation-table.md / coarse-key-table.md / rule-set-table.md / duplicate-rows.md / duplicate-events.jsonl / coarse-pair-results.jsonl）\n", *outDir)
	fmt.Printf("订单日志已写入 %s（%d 行）\n", logPath, len(msRows))
}

func buildDuplicateEvents(
	sc *keysrc.Scenario,
	pairs []keysrc.Pair,
	msCells []*keysrc.CellResult,
	msOutcomes map[string][]keysrc.PairOutcome,
	bizSources []keysrc.Source,
	bizOutcomes map[string]map[string][]keysrc.PairOutcome,
) []keysrc.DuplicateEvent {
	cellByGroup := map[string]*keysrc.CellResult{}
	for _, c := range msCells {
		cellByGroup[c.GroupID] = c
	}
	var events []keysrc.DuplicateEvent
	for _, g := range sc.Groups {
		gp := keysrc.PairsOfGroup(pairs, g.ID)
		mo := msOutcomes[g.ID]
		cell := cellByGroup[g.ID]
		for i, p := range gp {
			ev := keysrc.DuplicateEvent{
				GroupID: g.ID, GroupCode: g.Code, Customer: p.Customer, Index: p.Index,
				DeltaMS: p.DeltaMS, T1MS: p.T1MS, T2MS: p.T2MS, PhaseMS: p.PhaseMS,
				LegacyKey1: mo[i].Key1, LegacyKey2: mo[i].Key2,
				RuleOutcomes:       map[string]keysrc.RuleOutcome{},
				RecommendedRule:    "order_no",
				GroupObservedShare: cell.ObservedShare,
				GroupQFormula:      cell.QFormula,
				GroupDeviationPP:   cell.DeviationPP,
			}
			if len(mo[i].OrderIDs) >= 1 {
				ev.OrderID1 = mo[i].OrderIDs[0]
			}
			if len(mo[i].OrderIDs) >= 2 {
				ev.OrderID2 = mo[i].OrderIDs[1]
			}
			for _, src := range bizSources {
				bo := bizOutcomes[src.ID][g.ID][i]
				ev.RuleOutcomes[src.ID] = keysrc.RuleOutcome{
					SourceID:  src.ID,
					SecondHit: bo.Click2CacheHit,
					Executed:  bo.Executed,
					OrderIDs:  append([]string(nil), bo.OrderIDs...),
				}
			}
			events = append(events, ev)
		}
	}
	return events
}

func buildAnchors(
	sc *keysrc.Scenario,
	pairs []keysrc.Pair,
	msOutcomes map[string][]keysrc.PairOutcome,
	coarse []keysrc.CoarsePairResult,
	bizOutcomes map[string]map[string][]keysrc.PairOutcome,
) []anchorFact {
	coarseByCustomer := map[string]keysrc.CoarsePairResult{}
	for _, c := range coarse {
		coarseByCustomer[c.Customer] = c
	}
	// 锚点组的实测偏差从逐对明细重算（与 CoarseGroupSummary 同口径）。
	groupObs := map[string]int{}
	groupN := map[string]int{}
	groupQ := map[string]float64{}
	for _, c := range coarse {
		groupN[c.GroupID]++
		if !c.SecondHit {
			groupObs[c.GroupID]++
		}
	}
	for _, g := range sc.Groups {
		groupQ[g.ID] = g.Interval.TheoreticalQ(float64(sc.CoarsePrecisionMS))
	}
	var out []anchorFact
	for _, gid := range []string{"g1-fast-200ms", "g3-slow-5s"} {
		g, _ := sc.GroupByID(gid)
		gp := keysrc.PairsOfGroup(pairs, gid)
		p := gp[0]
		mo := msOutcomes[gid][0]
		cd := coarseByCustomer[p.Customer]
		rtHit := bizOutcomes["rule-order-no"][gid][0].Click2CacheHit
		q := groupQ[gid]
		obs := float64(groupObs[gid]) / float64(groupN[gid])
		out = append(out, anchorFact{
			GroupID: gid, GroupCode: g.Code, Label: g.Label,
			IntervalMS: p.DeltaMS, Customer: p.Customer,
			T1:               fmtMS(p.T1MS),
			T2:               fmtMS(p.T2MS),
			LegacyKey1:       mo.Key1,
			LegacyKey2:       mo.Key2,
			OrderID1:         firstOr(mo.OrderIDs, 0),
			OrderID2:         firstOr(mo.OrderIDs, 1),
			CoarseKeySameSec: cd.Key1 == cd.Key2,
			CoarseCrossed:    cd.KeyDiverged,
			CoarseGroupObs:   groupObs[gid],
			CoarseGroupQ:     keysrc.Round4(q),
			CoarseGroupDevPP: keysrc.Round2(keysrc.DeviationPP(obs, q)),
			RuleOrderNoHit2:  rtHit,
		})
	}
	return out
}

func buildRoundTrip(bizCells []*keysrc.CellResult) roundTripFact {
	rt := roundTripFact{
		RuleID:             "order_no",
		ExtraRTTPerSession: 1,
		TotalSessions:      totalCustomers,
		Note:               "取号在每次结算会话开始时做一次并在两次点击间复用；若把取号放在每次点击前且不等待/不复用，单号仍会不同，去重失败。",
	}
	for _, c := range bizCells {
		if c.SourceID != "rule-order-no" {
			continue
		}
		rt.NumberFetchCalls += c.NumberFetches
		rt.SubmitCalls += c.SubmitCalls
		rt.TotalCallsInRuleRun += c.Requests
	}
	rt.BaselineSubmitCalls = totalCustomers * 2 // 毫秒时间戳主运行：每会话 2 次提交，无取号
	rt.AddedCallsVsBaseline = rt.TotalCallsInRuleRun - rt.BaselineSubmitCalls
	for _, rtt := range []int{10, 30, 100} {
		rt.LatencyModel = append(rt.LatencyModel, rttRow{RTTMs: rtt, AddedFirstClickDelay: rtt})
	}
	return rt
}

func fmtMS(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04:05.000") + " UTC"
}

func firstOr(xs []string, i int) string {
	if i < len(xs) {
		return xs[i]
	}
	return ""
}

func sumInt[T any](xs []T, f func(T) int) int {
	var s int
	for _, x := range xs {
		s += f(x)
	}
	return s
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644)
}

func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "idemrecon 失败: %v\n", err)
	os.Exit(1)
}
