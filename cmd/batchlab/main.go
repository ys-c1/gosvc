// Command batchlab 是「批量导入返回码语义」的可复现证据实验室。
//
// 它做三件事：
//  1. 构造五批示例批次（B-EX01..B-EX05，每批恰好 100 条），逐行确定性生成结果；
//  2. 让四组调用方策略（G1 单码压平 / G2 全部失败才返错 / G3 有失败即返错 /
//     G4 四分类映射+结构化结果）各跑一遍，对照服务端真相与调用方日志，
//     输出误判明细（批次、码值、占比偏差）；
//  3. 用重试账本模拟整批重试与逐项幂等的差别，量化「全部失败才返错」类二值映射
//     导致的部分成功记录重复导入；并通过真实 api.App 中间件链验证 207/401/429。
//
// 所有随机量来自固定种子的 LCG，结果可复现；脚本自带断言，任一不变量不成立则退出码 1。
//
//	go run ./cmd/batchlab -out artifacts/returncode_lab/run
package main

import (
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gosvc/api"
	"gosvc/internal/batch"
)

const seed = uint64(20261203)

// ---------- 确定性随机 ----------

type lcg struct{ s uint64 }

func newLCG(s uint64) *lcg { return &lcg{s: s} }

func (r *lcg) u64() uint64 {
	r.s = r.s*6364136223846793005 + 1442695040888963407
	return r.s
}

func (r *lcg) n(k int) int { return int(r.u64() % uint64(k)) }

func shuffle[T any](r *lcg, xs []T) {
	for i := len(xs) - 1; i > 0; i-- {
		j := r.n(i + 1)
		xs[i], xs[j] = xs[j], xs[i]
	}
}

// ---------- 批次数据模型 ----------

type disp int

const (
	dOK disp = iota // 稳定成功：每次处理都提交
	dNonRetry       // 确定性失败：不可重试（字段/引用/配置/配额）
	dTransient      // 瞬时失败：首次失败，再次处理成功（依赖超时/锁冲突）
)

type item struct {
	pos       int
	key       string
	d         disp
	code      string
	msg       string
	retryable bool
}

type batchDef struct {
	id           string
	title        string
	seed         uint64
	okN          int
	mix          map[string]int // 失败码 -> 条数
	okFirst      bool            // E02：成功行排在文件前部（事故原型的连续半批）
	faultAfter   int             // 首次尝试在提交满该条数后注入 INFRA_RESET
}

type Batch struct {
	def   batchDef
	items []item
}

var failCatalog = map[string]struct {
	msg     string
	retry   bool
}{
	"E_FIELD":       {"字段校验失败：类型/枚举不合法", false},
	"E_REF":         {"关联引用不存在", false},
	"E_CONFIG":      {"租户导入配置缺失", false},
	"E_QUOTA":       {"批次配额不足", false},
	"E_DEP_TIMEOUT": {"下游依赖超时", true},
}

func buildBatches() []*Batch {
	defs := []batchDef{
		{id: "B-EX01", title: "全部成功", seed: 101, okN: 100},
		{id: "B-EX02", title: "一半成功一半失败（事故原型）", seed: 202, okN: 50,
			mix:        map[string]int{"E_FIELD": 28, "E_REF": 14, "E_DEP_TIMEOUT": 8},
			okFirst:    true,
			faultAfter: 50},
		{id: "B-EX03", title: "多数成功（87/13）", seed: 303, okN: 87,
			mix: map[string]int{"E_FIELD": 7, "E_REF": 4, "E_DEP_TIMEOUT": 2}},
		{id: "B-EX04", title: "少数成功（12/88）", seed: 404, okN: 12,
			mix: map[string]int{"E_FIELD": 44, "E_REF": 28, "E_QUOTA": 10, "E_DEP_TIMEOUT": 6}},
		{id: "B-EX05", title: "全部失败（0/100）", seed: 505, okN: 0,
			mix: map[string]int{"E_CONFIG": 60, "E_FIELD": 34, "E_DEP_TIMEOUT": 6}},
	}
	out := make([]*Batch, 0, len(defs))
	for _, d := range defs {
		var specs []struct {
			d    disp
			code string
		}
		for i := 0; i < d.okN; i++ {
			specs = append(specs, struct {
				d    disp
				code string
			}{d: dOK})
		}
		// 固定码序展开失败项，保证构造确定。
		codes := []string{"E_CONFIG", "E_FIELD", "E_REF", "E_QUOTA", "E_DEP_TIMEOUT"}
		for _, code := range codes {
			n := d.mix[code]
			cat := failCatalog[code]
			dd := dNonRetry
			if cat.retry {
				dd = dTransient
			}
			for i := 0; i < n; i++ {
				specs = append(specs, struct {
					d    disp
					code string
				}{d: dd, code: code})
			}
		}
		if !d.okFirst {
			shuffle(newLCG(d.seed), specs)
		}
		b := &Batch{def: d}
		for i, sp := range specs {
			it := item{pos: i, key: fmt.Sprintf("%s-R%03d", d.id, i+1), d: sp.d, code: sp.code}
			if sp.code != "" {
				c := failCatalog[sp.code]
				it.msg = c.msg
				it.retryable = c.retry
			}
			b.items = append(b.items, it)
		}
		out = append(out, b)
	}
	return out
}

// execAttempt 执行一次整批处理。返回本次尝试中【已持久化提交】的逻辑记录键，
// 以及是否在中途遭遇 INFRA_RESET（请求级失败，提交并未回滚）。
// 模型：每条记录独立提交；dTransient 首次失败、第 2 次及以后成功。
func execAttempt(b *Batch, attempt int, injectFault bool) (committed []string, aborted bool) {
	for _, it := range b.items {
		if injectFault && attempt == 1 && b.def.faultAfter > 0 && len(committed) == b.def.faultAfter {
			return committed, true
		}
		switch it.d {
		case dOK:
			committed = append(committed, it.key)
		case dNonRetry:
			// 确定性失败，不提交。
		case dTransient:
			if attempt >= 2 {
				committed = append(committed, it.key)
			}
		}
	}
	return committed, false
}

func firstCallOK(b *Batch) int {
	comm, _ := execAttempt(b, 1, false)
	return len(comm)
}

// ---------- 日志与输出 ----------

type reporter struct {
	lines []string
}

func (r *reporter) printf(format string, args ...any) {
	s := fmt.Sprintf(format, args...)
	fmt.Print(s)
	r.lines = append(r.lines, strings.TrimRight(s, "\n"))
}

func writeCSV(path string, header []string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	if err := w.Write(header); err != nil {
		return err
	}
	if err := w.WriteAll(rows); err != nil {
		return err
	}
	w.Flush()
	return w.Error()
}

func itoa(n int) string { return fmt.Sprintf("%d", n) }

// ---------- Phase A：四组策略 × 调用方日志对照 ----------

type groupPolicy struct {
	id       string
	name     string
	policy   string
	codeOf   func(cat batch.Category) int // 完成态批次的码映射
	structed bool                         // 是否消费结构化计数
}

func groups() []groupPolicy {
	return []groupPolicy{
		{id: "G1", name: "单码压平（事故现状）",
			policy: "所有已处理批次一律 200 + 无逐项结构的扁平体；调用方按 200 登记全成功",
			codeOf: func(batch.Category) int { return 200 }},
		{id: "G2", name: "全部失败才返错",
			policy: "all_ok/partial -> 200；仅 all_failed -> 500；体仍扁平；调用方对 5xx 整批重试",
			codeOf: func(c batch.Category) int {
				if c == batch.CatAllFailed {
					return 500
				}
				return 200
			}},
		{id: "G3", name: "有失败即返错",
			policy: "仅 all_ok -> 200；partial/all_failed -> 500；调用方对 500 整批重试（无逐项幂等键）",
			codeOf: func(c batch.Category) int {
				if c == batch.CatAllOK {
					return 200
				}
				return 500
			}},
		{id: "G4", name: "四分类映射 + 结构化结果",
			policy: "200/207/422 三码对应 BatchResult 三 outcome；Rejected 走 ErrorEnvelope 码族；按明细定向重试",
			codeOf: func(c batch.Category) int { return batch.CodeFor(c) },
			structed: true},
	}
}

type callerLogRow struct {
	Group, BatchID, Title, Outcome string
	Code, LoggedOK, LoggedFail     int
	TrueOK, TrueFail               int
	Action                         string
}

type misjudgmentRow struct {
	Group, BatchID, Code, Consequence string
	TrueRatio, LoggedRatio, DevPP     float64
}

type groupComparison struct {
	Group               string `json:"group"`
	Name                string `json:"name"`
	Policy              string `json:"policy"`
	TruthPartialBatches int    `json:"truth_partial_batches"`
	LoggedPartialBatches int   `json:"logged_partial_batches"`
	TruthOKRecords      int    `json:"truth_ok_records"`
	LoggedOKRecords     int    `json:"logged_ok_records"`
	MisjudgedBatches    int    `json:"misjudged_batches"`
	MaxDeviationPP      float64 `json:"max_deviation_pp"`
	ClaimedMinusTruth   int    `json:"claimed_minus_truth_records"`
}

func phaseA(bs []*Batch, gs []groupPolicy, rep *reporter, outDir string) (
	[]callerLogRow, []misjudgmentRow, []groupComparison) {
	var logs []callerLogRow
	var mis []misjudgmentRow
	var comps []groupComparison

	logCSV := [][]string{{"group", "batch_id", "batch_title", "attempt", "observed_code",
		"log_outcome", "logged_ok", "logged_failed", "true_ok", "true_failed", "action"}}
	misCSV := [][]string{{"group", "batch_id", "observed_code", "true_success_ratio",
		"logged_success_ratio", "deviation_pp", "consequence"}}
	compCSV := [][]string{{"group", "name", "truth_partial_batches", "logged_partial_batches",
		"truth_ok_records", "logged_ok_records", "misjudged_batches", "max_deviation_pp",
		"claimed_minus_truth_records"}}

	for _, g := range gs {
		cmp := groupComparison{Group: g.id, Name: g.name, Policy: g.policy}
		for _, b := range bs {
			trueOK := firstCallOK(b)
			trueFail := 100 - trueOK
			cat, _ := batch.Classify(100, trueOK)
			code := g.codeOf(cat)

			var loggedOK, loggedFail int
			var outcome, action string
			switch {
			case g.structed:
				loggedOK, loggedFail = trueOK, trueFail
				outcome = cat.String()
				switch cat {
				case batch.CatAllOK:
					action = "登记完成，不重试"
				case batch.CatPartial:
					action = "解析 failures，仅对 retryable 项按 record_key 定向幂等重试"
				case batch.CatAllFailed:
					action = "按 failure.code 修复后用同一 batch_id 整批重投"
				default:
					action = "按 ErrorEnvelope 码族处置"
				}
			case code == 200:
				loggedOK, loggedFail = 100, 0
				outcome = "full_success_assumed"
				action = "调用方日志登记 100/100 全成功，关闭批次，不重试"
			default: // 500
				loggedOK, loggedFail = 0, 100
				outcome = "batch_error_assumed_total_failure"
				action = "调用方按整批失败处理：触发整批重试循环（Phase B 量化）"
			}

			logs = append(logs, callerLogRow{
				Group: g.id, BatchID: b.def.id, Title: b.def.title, Outcome: outcome,
				Code: code, LoggedOK: loggedOK, LoggedFail: loggedFail,
				TrueOK: trueOK, TrueFail: trueFail, Action: action,
			})
			logCSV = append(logCSV, []string{g.id, b.def.id, b.def.title, "1", itoa(code),
				outcome, itoa(loggedOK), itoa(loggedFail), itoa(trueOK), itoa(trueFail), action})

			if cat == batch.CatPartial {
				cmp.TruthPartialBatches++
			}
			if outcome == "partial" {
				cmp.LoggedPartialBatches++
			}
			cmp.TruthOKRecords += trueOK
			cmp.LoggedOKRecords += loggedOK

			dev := absInt(loggedOK - trueOK) // 每批 100 条，计数差即百分点差
			if loggedOK != trueOK {
				cmp.MisjudgedBatches++
				if float64(dev) > cmp.MaxDeviationPP {
					cmp.MaxDeviationPP = float64(dev)
				}
				conv := consequence(g.id, cat)
				mr := misjudgmentRow{
					Group: g.id, BatchID: b.def.id, Code: itoa(code), Consequence: conv,
					TrueRatio: float64(trueOK) / 100, LoggedRatio: float64(loggedOK) / 100,
					DevPP: float64(dev),
				}
				mis = append(mis, mr)
				misCSV = append(misCSV, []string{g.id, b.def.id, itoa(code),
					fmt.Sprintf("%.2f", mr.TrueRatio), fmt.Sprintf("%.2f", mr.LoggedRatio),
					fmt.Sprintf("%d", dev), conv})
			}
		}
		cmp.ClaimedMinusTruth = cmp.LoggedOKRecords - cmp.TruthOKRecords
		comps = append(comps, cmp)
		compCSV = append(compCSV, []string{g.id, g.name, itoa(cmp.TruthPartialBatches),
			itoa(cmp.LoggedPartialBatches), itoa(cmp.TruthOKRecords), itoa(cmp.LoggedOKRecords),
			itoa(cmp.MisjudgedBatches), fmt.Sprintf("%.0f", cmp.MaxDeviationPP),
			itoa(cmp.ClaimedMinusTruth)})
	}

	mustWriteCSV(rep, filepath.Join(outDir, "caller_log.csv"), logCSV[0], logCSV[1:])
	mustWriteCSV(rep, filepath.Join(outDir, "misjudgments.csv"), misCSV[0], misCSV[1:])
	mustWriteCSV(rep, filepath.Join(outDir, "group_comparison.csv"), compCSV[0], compCSV[1:])
	return logs, mis, comps
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func consequence(group string, cat batch.Category) string {
	switch group {
	case "G1":
		return "唯一码 200 压平三类结果：调用方记全成功，真实失败项永不重试（静默丢失）"
	case "G2":
		if cat == batch.CatPartial {
			return "partial 被映到 200：失败项不重试（丢失）；错误码路径上的整批重试会叠加已提交部分（重复导入）"
		}
		return "全败映到 500：调用方只能整批重试，无逐项明细"
	case "G3":
		return "partial 被映到 500：调用方按全败整批重试，已成功记录被重复插入"
	default:
		return ""
	}
}

// ---------- Phase B：重试账本（重复导入量化） ----------

type ledger struct {
	naive       bool // true=每次写入都是新物理行（无记录级幂等）；false=record_key upsert
	writeEvents int
	keys        map[string]int
}

func newLedger(naive bool) *ledger { return &ledger{naive: naive, keys: map[string]int{}} }

func (l *ledger) write(keys []string) {
	for _, k := range keys {
		l.writeEvents++
		l.keys[k]++
	}
}

func (l *ledger) physicalRows() int {
	if l.naive {
		return l.writeEvents
	}
	return len(l.keys)
}
func (l *ledger) distinct() int    { return len(l.keys) }
func (l *ledger) duplicates() int { return l.physicalRows() - l.distinct() }

type ledgerRow struct {
	Group, BatchID, Codes string
	Attempts              int
	WriteEvents           int
	PhysicalRows          int
	DistinctKeys          int
	DuplicateRows         int
	NeverImported         int
	TargetedRetry         int
	FinalCode             int
}

type ledgerSummary struct {
	Group                 string `json:"group"`
	WriteEvents           int    `json:"write_events"`
	PhysicalRows          int    `json:"physical_rows"`
	DistinctCommitted     int    `json:"distinct_committed_logical_records"`
	DuplicateRows         int    `json:"duplicate_rows"`
	NeverImported         int    `json:"records_never_imported"`
	TargetedRetryItems    int    `json:"targeted_retry_items"`
}

func phaseB(bs []*Batch, gs []groupPolicy, rep *reporter, outDir string) ([]ledgerRow, []ledgerSummary) {
	var rows []ledgerRow
	var sums []ledgerSummary
	csvRows := [][]string{{"group", "batch_id", "codes_sequence", "attempts", "write_events",
		"physical_rows", "distinct_committed_keys", "duplicate_rows", "records_never_imported",
		"targeted_retry_items", "final_code"}}

	for _, g := range gs {
		sum := ledgerSummary{Group: g.id}
		for _, b := range bs {
			l := newLedger(!g.structed) // G1/G2/G3 无记录级幂等；G4 upsert
			var codes []int
			targeted := 0
			finalCode := 0

			if g.structed {
				// G4：请求级 5xx 时用同一 batch 幂等键整批重试（至多 1 次）；
				// 完成态一律走规范四分类码。
				for attempt := 1; ; attempt++ {
					comm, aborted := execAttempt(b, attempt, attempt == 1)
					l.write(comm)
					code := 500
					if !aborted {
						cat, _ := batch.Classify(100, len(comm))
						code = batch.CodeFor(cat)
					}
					codes = append(codes, code)
					finalCode = code
					if code != 500 || attempt >= 2 {
						break
					}
				}
				// 定向重试：只捞仍未提交的 retryable 瞬时项，按 record_key upsert。
				var targets []string
				for _, it := range b.items {
					if it.d == dTransient {
						if _, ok := l.keys[it.key]; !ok {
							targets = append(targets, it.key)
						}
					}
				}
				if len(targets) > 0 {
					l.write(targets)
					targeted = len(targets)
				}
			} else {
				// G1/G2/G3：调用方只认码；5xx 即整批重发，每次用新的尝试键、
				// 写入路径无 record_key 去重；最多 3 次尝试。
				for attempt := 1; attempt <= 3; attempt++ {
					comm, aborted := execAttempt(b, attempt, attempt == 1)
					l.write(comm)
					code := 500
					if !aborted {
						trueOK := len(comm)
						cat, _ := batch.Classify(100, trueOK)
						code = g.codeOf(cat)
					}
					codes = append(codes, code)
					finalCode = code
					if code != 500 {
						break
					}
				}
			}

			codeSeq := make([]string, len(codes))
			for i, c := range codes {
				codeSeq[i] = itoa(c)
			}
			row := ledgerRow{
				Group: g.id, BatchID: b.def.id, Codes: strings.Join(codeSeq, "→"),
				Attempts: len(codes), WriteEvents: l.writeEvents,
				PhysicalRows: l.physicalRows(), DistinctKeys: l.distinct(),
				DuplicateRows: l.duplicates(), NeverImported: 100 - l.distinct(),
				TargetedRetry: targeted, FinalCode: finalCode,
			}
			rows = append(rows, row)
			csvRows = append(csvRows, []string{g.id, b.def.id, row.Codes, itoa(row.Attempts),
				itoa(row.WriteEvents), itoa(row.PhysicalRows), itoa(row.DistinctKeys),
				itoa(row.DuplicateRows), itoa(row.NeverImported), itoa(targeted), itoa(finalCode)})

			sum.WriteEvents += row.WriteEvents
			sum.PhysicalRows += row.PhysicalRows
			sum.DistinctCommitted += row.DistinctKeys
			sum.DuplicateRows += row.DuplicateRows
			sum.NeverImported += row.NeverImported
			sum.TargetedRetryItems += targeted
		}
		sums = append(sums, sum)
	}
	mustWriteCSV(rep, filepath.Join(outDir, "retry_ledger.csv"), csvRows[0], csvRows[1:])

	sumCSV := [][]string{{"group", "write_events", "physical_rows", "distinct_committed",
		"duplicate_rows", "records_never_imported", "targeted_retry_items"}}
	for _, s := range sums {
		sumCSV = append(sumCSV, []string{s.Group, itoa(s.WriteEvents), itoa(s.PhysicalRows),
			itoa(s.DistinctCommitted), itoa(s.DuplicateRows), itoa(s.NeverImported),
			itoa(s.TargetedRetryItems)})
	}
	mustWriteCSV(rep, filepath.Join(outDir, "retry_ledger_summary.csv"), sumCSV[0], sumCSV[1:])
	return rows, sums
}

// ---------- 真实中间件链探针 ----------

type probeRow struct {
	Name   string `json:"name"`
	Code   int    `json:"code"`
	Detail string `json:"detail"`
	OK     bool   `json:"ok"`
}

func itemResultsOf(b *Batch) []batch.ItemResult {
	items := make([]batch.ItemResult, 0, len(b.items))
	for _, it := range b.items {
		r := batch.ItemResult{Index: it.pos + 1, RecordKey: it.key}
		if it.d == dOK {
			r.Status = "ok"
		} else {
			r.Status = "failed"
			r.Code = it.code
			r.Message = it.msg
			r.Retryable = it.retryable
		}
		items = append(items, r)
	}
	return items
}

func middlewareProbe(bs []*Batch, rep *reporter, outDir string) []probeRow {
	e02 := bs[1]
	app, err := api.New(api.DefaultOptions())
	if err != nil {
		panic(err)
	}
	app.Router.Add("POST", "/v1/imports", func(c *api.Ctx) {
		r, _ := batch.NewResult("B-EX02", itemResultsOf(e02))
		batch.Respond(c, r)
	})

	var probes []probeRow

	r1 := app.Serve(&api.Req{Method: "POST", Path: "/v1/imports", Token: "t-demo"})
	probes = append(probes, probeRow{Name: "E02 合法租户调用（207 契约）", Code: r1.Code,
		Detail: "body 含 outcome=partial 与 50 条 failures", OK: r1.Code == 207 && strings.Contains(string(r1.Body), `"outcome": "partial"`)})

	r2 := app.Serve(&api.Req{Method: "POST", Path: "/v1/imports", Token: "wrong-token"})
	probes = append(probes, probeRow{Name: "错误令牌（TenantAuth 拒绝）", Code: r2.Code,
		Detail: "中间件链 TenantAuth -> Abort(401)", OK: r2.Code == 401})

	rateApp, err := api.New(api.DefaultOptions())
	if err != nil {
		panic(err)
	}
	rateApp.Router.Add("POST", "/v1/imports", func(c *api.Ctx) {
		r, _ := batch.NewResult("B-EX02", itemResultsOf(bs[1]))
		batch.Respond(c, r)
	})
	codeCount := map[int]int{}
	for i := 0; i < 12; i++ {
		rr := rateApp.Serve(&api.Req{Method: "POST", Path: "/v1/imports", Token: "t-demo"})
		codeCount[rr.Code]++
	}
	probes = append(probes, probeRow{Name: "令牌桶连发 12 次（容量 10）", Code: 429,
		Detail: fmt.Sprintf("码分布 %v（期望 207×10 + 429×2）", codeCount),
		OK: codeCount[207] == 10 && codeCount[429] == 2})

	csvRows := [][]string{{"probe", "code", "detail", "pass"}}
	for _, p := range probes {
		csvRows = append(csvRows, []string{p.Name, itoa(p.Code), p.Detail, map[bool]string{true: "PASS", false: "FAIL"}[p.OK]})
	}
	mustWriteCSV(rep, filepath.Join(outDir, "middleware_probe.csv"), csvRows[0], csvRows[1:])
	return probes
}

// ---------- 检查 ----------

type check struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	Detail string `json:"detail"`
}

func mustWriteCSV(rep *reporter, path string, header []string, rows [][]string) {
	if err := writeCSV(path, header, rows); err != nil {
		rep.printf("写入 CSV 失败 %s: %v\n", path, err)
		os.Exit(1)
	}
}

func main() {
	out := flag.String("out", "artifacts/returncode_lab/run", "证据输出目录")
	flag.Parse()
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mkdir:", err)
		os.Exit(1)
	}
	rep := &reporter{}
	rep.printf("# 批量导入返回码语义证据实验（seed=%d，确定性可复现）\n\n", seed)

	bs := buildBatches()
	gs := groups()

	// 0. 映射集合
	rep.printf("## 0. 返回码 ↔ 结果结构映射集合（|M| = |C| = 4）\n\n")
	rep.printf("| 分类 | 判据 | 返回码 | 结构 | outcome | 调用方动作 |\n")
	rep.printf("|---|---|---:|---|---|---|\n")
	for _, m := range batch.MappingSet() {
		code := itoa(m.Code)
		if m.CodeFamily != "" {
			code = m.CodeFamily + "（规范码 " + itoa(m.Code) + "）"
		}
		crit := map[batch.Category]string{
			batch.CatAllOK:     "succeeded=100",
			batch.CatPartial:   "0<succeeded<100",
			batch.CatAllFailed: "succeeded=0 且已逐项处理",
			batch.CatRejected:  "未进入逐项处理（中间件/信封校验）",
		}[m.Category]
		rep.printf("| %s | %s | %s | `%s` | `%s` | %s |\n",
			m.Category.Label(), crit, code, m.Schema, m.Outcome, m.CallerAction)
	}
	rep.printf("\n")

	// 1. 五批示例
	rep.printf("## 1. 五批示例批次（每批 100 条）\n\n")
	rep.printf("| 批次 | 名称 | 总数 | 成功 | 失败 | 分类 | 规范码 | 可重试失败 | 失败码分布 | 首次故障点 |\n")
	rep.printf("|---|---|---:|---:|---:|---|---:|---:|---|---|\n")
	exCSV := [][]string{{"batch_id", "title", "total", "ok_first_call", "failed_first_call",
		"category", "canonical_code", "retryable_failed", "nonretry_failed", "failure_mix", "fault_after"}}
	itemCSV := [][]string{{"batch_id", "position", "record_key", "disposition", "code", "retryable"}}
	for _, b := range bs {
		ok := firstCallOK(b)
		cat, _ := batch.Classify(100, ok)
		retry, nonRetry := 0, 0
		mixParts := []string{}
		for _, code := range []string{"E_CONFIG", "E_FIELD", "E_REF", "E_QUOTA", "E_DEP_TIMEOUT"} {
			if n := b.def.mix[code]; n > 0 {
				mixParts = append(mixParts, fmt.Sprintf("%s×%d", code, n))
				if failCatalog[code].retry {
					retry += n
				} else {
					nonRetry += n
				}
			}
		}
		rep.printf("| %s | %s | 100 | %d | %d | %s | %d | %d | %s | %s |\n",
			b.def.id, b.def.title, ok, 100-ok, cat.Label(), batch.CodeFor(cat), retry,
			strings.Join(mixParts, "，"),
			func() string {
				if b.def.faultAfter > 0 {
					return itoa(b.def.faultAfter)
				}
				return "-"
			}())
		exCSV = append(exCSV, []string{b.def.id, b.def.title, "100", itoa(ok), itoa(100 - ok),
			cat.String(), itoa(batch.CodeFor(cat)), itoa(retry), itoa(nonRetry),
			strings.Join(mixParts, ";"), itoa(b.def.faultAfter)})
		for _, it := range b.items {
			d := map[disp]string{dOK: "ok", dNonRetry: "nonretry_failed", dTransient: "transient_failed"}[it.d]
			itemCSV = append(itemCSV, []string{b.def.id, itoa(it.pos + 1), it.key, d, it.code,
				map[bool]string{true: "true", false: "false"}[it.retryable]})
		}
	}
	rep.printf("\n逐行明细见 `example_items.csv`（500 行）。\n\n")
	mustWriteCSV(rep, filepath.Join(*out, "example_batches.csv"), exCSV[0], exCSV[1:])
	mustWriteCSV(rep, filepath.Join(*out, "example_items.csv"), itemCSV[0], itemCSV[1:])

	// 2. Phase A
	rep.printf("## 2. 四组策略 × 调用方日志对照（首次调用，无故障）\n\n")
	_, mis, comps := phaseA(bs, gs, rep, *out)

	rep.printf("### 2.1 码值矩阵（调用方实际收到的码）\n\n")
	rep.printf("| 组 | 策略 | " + strings.Join(batchIDs(bs), " | ") + " |\n")
	rep.printf("|---|---|" + strings.Repeat("---:|", len(bs)) + "\n")
	for _, g := range gs {
		codes := []string{}
		for _, b := range bs {
			ok := firstCallOK(b)
			cat, _ := batch.Classify(100, ok)
			codes = append(codes, itoa(g.codeOf(cat)))
		}
		rep.printf("| %s | %s | %s |\n", g.id, g.name, strings.Join(codes, " | "))
	}
	rep.printf("\n")

	rep.printf("### 2.2 组级对照（服务端真相 vs 调用方日志）\n\n")
	rep.printf("| 组 | 策略 | 真实部分成功批次数 | 日志记为部分的批次数 | 真实成功记录数 | 日志登记成功数 | 误判批次数 | 最大占比偏差(pp) | 登记−真相(条) |\n")
	rep.printf("|---|---|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, c := range comps {
		rep.printf("| %s | %s | %d | %d | %d | %d | %d | %.0f | %+d |\n",
			c.Group, c.Name, c.TruthPartialBatches, c.LoggedPartialBatches,
			c.TruthOKRecords, c.LoggedOKRecords, c.MisjudgedBatches, c.MaxDeviationPP,
			c.ClaimedMinusTruth)
	}
	rep.printf("\n")

	rep.printf("### 2.3 误判明细（批次 / 码值 / 占比偏差）\n\n")
	if len(mis) == 0 {
		rep.printf("无。\n\n")
	} else {
		rep.printf("| 组 | 批次 | 收到码值 | 真实成功占比 | 日志成功占比 | 占比偏差(pp) | 后果 |\n")
		rep.printf("|---|---|---:|---:|---:|---:|---|\n")
		for _, m := range mis {
			rep.printf("| %s | %s | `%s` | %.0f%% | %.0f%% | **%.0f** | %s |\n",
				m.Group, m.BatchID, m.Code, m.TrueRatio * 100, m.LoggedRatio * 100, m.DevPP, m.Consequence)
		}
		rep.printf("\n")
	}

	// 3. Phase B
	rep.printf("## 3. 重试账本：整批重试 vs 逐项幂等（重复导入量化）\n\n")
	rep.printf("故障模型：B-EX02 首次尝试在提交满 50 条合法行后遭遇 INFRA_RESET（请求级 500，已提交不回滚，\n")
	rep.printf("对应本仓库 `mw.Recover` 转 500 与 `tx.Unit` 吞掉补偿错误的真实形态）；瞬时失败项第 2 次处理恢复。\n")
	rep.printf("G1/G2/G3 调用方对 5xx 整批重发、每次新尝试键、写入无 record_key 去重；G4 用稳定 batch 键 + record_key upsert + 定向重试。\n\n")
	rows, sums := phaseB(bs, gs, rep, *out)
	rep.printf("| 组 | 批次 | 码序列 | 尝试数 | 写入事件 | 物理行数 | 去重后逻辑记录 | 重复行 | 从未导入 | 定向重试 |\n")
	rep.printf("|---|---|---|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, r := range rows {
		rep.printf("| %s | %s | `%s` | %d | %d | %d | %d | **%d** | %d | %d |\n",
			r.Group, r.BatchID, r.Codes, r.Attempts, r.WriteEvents, r.PhysicalRows,
			r.DistinctKeys, r.DuplicateRows, r.NeverImported, r.TargetedRetry)
	}
	rep.printf("\n### 3.1 组级账本汇总\n\n")
	rep.printf("| 组 | 写入事件 | 物理行数 | 已提交逻辑记录 | 重复导入行 | 从未导入 | 定向恢复项 |\n")
	rep.printf("|---|---:|---:|---:|---:|---:|---:|\n")
	for _, s := range sums {
		rep.printf("| %s | %d | %d | %d | **%d** | %d | %d |\n",
			s.Group, s.WriteEvents, s.PhysicalRows, s.DistinctCommitted,
			s.DuplicateRows, s.NeverImported, s.TargetedRetryItems)
	}
	rep.printf("\n")

	// 4. 中间件探针
	rep.printf("## 4. 真实 api.App 中间件链探针\n\n")
	probes := middlewareProbe(bs, rep, *out)
	rep.printf("| 探针 | 码值 | 观察 | 断言 |\n|---|---:|---|---|\n")
	for _, p := range probes {
		rep.printf("| %s | %d | %s | %s |\n", p.Name, p.Code, p.Detail, passStr(p.OK))
	}
	rep.printf("\n")

	// 5. 断言
	checks := runChecks(bs, comps, mis, rows, sums, probes)
	rep.printf("## 5. 不变量断言\n\n")
	allOK := true
	for _, c := range checks {
		if !c.OK {
			allOK = false
		}
		rep.printf("- [%s] %s — %s\n", passStr(c.OK), c.Name, c.Detail)
	}
	rep.printf("\n总体：%s\n", map[bool]string{true: "全部断言通过（EXIT=0）", false: "存在断言失败（EXIT=1）"}[allOK])

	// 结构化结果
	result := map[string]any{
		"seed": seed, "generated_at": timeNow(), "lab": "batch-returncode-semantics",
		"mapping_cardinality": map[string]int{"categories": len(batch.Categories()), "mappings": len(batch.MappingSet())},
		"example_batches":     bs,
		"phase_a_groups":      comps,
		"misjudgments":        mis,
		"phase_b_rows":        rows,
		"phase_b_summary":     sums,
		"middleware_probes":   probes,
		"checks":              checks,
		"all_checks_pass":     allOK,
	}
	// bs 含不可序列化的 item，单独导出摘要。
	batchSummary := []map[string]any{}
	for _, b := range bs {
		ok := firstCallOK(b)
		batchSummary = append(batchSummary, map[string]any{
			"batch_id": b.def.id, "title": b.def.title, "total": len(b.items),
			"first_call_ok": ok, "first_call_failed": 100 - ok,
			"category": batch.Category(
				mustCat(100, ok)).String(), "canonical_code": batch.CodeFor(mustCat(100, ok)),
			"fault_after": b.def.faultAfter,
		})
	}
	result["example_batches"] = batchSummary
	jb, _ := json.MarshalIndent(result, "", "  ")
	if err := os.WriteFile(filepath.Join(*out, "sim_result.json"), jb, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "write json:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(filepath.Join(*out, "run_log.txt"), []byte(strings.Join(rep.lines, "\n")+"\n"), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "write log:", err)
		os.Exit(1)
	}
	if !allOK {
		os.Exit(1)
	}
}

func batchIDs(bs []*Batch) []string {
	ids := make([]string, len(bs))
	for i, b := range bs {
		ids[i] = b.def.id
	}
	return ids
}

func mustCat(total, ok int) batch.Category {
	c, err := batch.Classify(total, ok)
	if err != nil {
		panic(err)
	}
	return c
}

func passStr(ok bool) string {
	if ok {
		return "PASS"
	}
	return "FAIL"
}

func timeNow() string { return "deterministic-run" }

func runChecks(bs []*Batch, comps []groupComparison, mis []misjudgmentRow,
	rows []ledgerRow, sums []ledgerSummary, probes []probeRow) []check {
	var cs []check
	add := func(name string, ok bool, detail string) {
		cs = append(cs, check{Name: name, OK: ok, Detail: detail})
	}

	add("五批每批 100 条", len(bs) == 5 && func() bool {
		for _, b := range bs {
			if len(b.items) != 100 {
				return false
			}
		}
		return true
	}(), fmt.Sprintf("批数=%d，各批条数均为 100", len(bs)))

	add("映射数=分类数=4", len(batch.MappingSet()) == len(batch.Categories()) && len(batch.MappingSet()) == 4,
		fmt.Sprintf("mappings=%d categories=%d", len(batch.MappingSet()), len(batch.Categories())))

	// Phase A 期望值（由确定性模型设计）。
	wantComp := map[string]groupComparison{
		"G1": {TruthPartialBatches: 3, LoggedPartialBatches: 0, TruthOKRecords: 249, LoggedOKRecords: 500, MisjudgedBatches: 4, MaxDeviationPP: 100, ClaimedMinusTruth: 251},
		"G2": {TruthPartialBatches: 3, LoggedPartialBatches: 0, TruthOKRecords: 249, LoggedOKRecords: 400, MisjudgedBatches: 3, MaxDeviationPP: 88, ClaimedMinusTruth: 151},
		"G3": {TruthPartialBatches: 3, LoggedPartialBatches: 0, TruthOKRecords: 249, LoggedOKRecords: 100, MisjudgedBatches: 3, MaxDeviationPP: 87, ClaimedMinusTruth: -149},
		"G4": {TruthPartialBatches: 3, LoggedPartialBatches: 3, TruthOKRecords: 249, LoggedOKRecords: 249, MisjudgedBatches: 0, MaxDeviationPP: 0, ClaimedMinusTruth: 0},
	}
	for _, c := range comps {
		w := wantComp[c.Group]
		ok := c.TruthPartialBatches == w.TruthPartialBatches && c.LoggedPartialBatches == w.LoggedPartialBatches &&
			c.TruthOKRecords == w.TruthOKRecords && c.LoggedOKRecords == w.LoggedOKRecords &&
			c.MisjudgedBatches == w.MisjudgedBatches && c.MaxDeviationPP == w.MaxDeviationPP &&
			c.ClaimedMinusTruth == w.ClaimedMinusTruth
		add("PhaseA 组对照 "+c.Group, ok, fmt.Sprintf("got %+v", c))
	}
	add("误判明细行数=10（G1×4 + G2×3 + G3×3 + G4×0）", len(mis) == 10, fmt.Sprintf("rows=%d", len(mis)))

	// Phase B 汇总期望。
	wantSum := map[string]ledgerSummary{
		"G1": {WriteEvents: 307, PhysicalRows: 307, DistinctCommitted: 257, DuplicateRows: 50, NeverImported: 243, TargetedRetryItems: 0},
		"G2": {WriteEvents: 313, PhysicalRows: 313, DistinctCommitted: 263, DuplicateRows: 50, NeverImported: 237, TargetedRetryItems: 0},
		"G3": {WriteEvents: 591, PhysicalRows: 591, DistinctCommitted: 271, DuplicateRows: 320, NeverImported: 229, TargetedRetryItems: 0},
		"G4": {WriteEvents: 321, PhysicalRows: 271, DistinctCommitted: 271, DuplicateRows: 0, NeverImported: 229, TargetedRetryItems: 14},
	}
	for _, s := range sums {
		w := wantSum[s.Group]
		ok := s.WriteEvents == w.WriteEvents && s.PhysicalRows == w.PhysicalRows &&
			s.DistinctCommitted == w.DistinctCommitted && s.DuplicateRows == w.DuplicateRows &&
			s.NeverImported == w.NeverImported && s.TargetedRetryItems == w.TargetedRetryItems
		add("PhaseB 账本汇总 "+s.Group, ok, fmt.Sprintf("got %+v", s))
	}
	// 头条证据：G2 的 B-EX02 产生 50 条重复行（部分成功记录被重复导入）。
	var g2e02 *ledgerRow
	for i := range rows {
		if rows[i].Group == "G2" && rows[i].BatchID == "B-EX02" {
			g2e02 = &rows[i]
		}
	}
	add("G2/B-EX02 部分成功记录被重复导入 50 行", g2e02 != nil && g2e02.DuplicateRows == 50,
		fmt.Sprintf("row=%+v", g2e02))
	var g4Dup int
	for _, r := range rows {
		if r.Group == "G4" {
			g4Dup += r.DuplicateRows
		}
	}
	add("G4 全部批次零重复", g4Dup == 0, fmt.Sprintf("G4 五个批次重复行合计=%d（upsert 账本）", g4Dup))

	probeOK := true
	detail := ""
	for _, p := range probes {
		if !p.OK {
			probeOK = false
		}
		detail += p.Name + "=" + itoa(p.Code) + "; "
	}
	add("真实中间件链 207/401/429 探针", probeOK, detail)
	return cs
}
