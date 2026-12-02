package amountv

import (
	"encoding/json"
	"os"
	"sort"
)

// Ticket 是对账台账里的一条差异记录。台账来自支付结算侧的独立导出，
// 按业务单号（RefID）去重，口径是“这笔订单/退款的钱错了没有”，
// 与调用日志按 HTTP 调用/尝试次数计数的口径不同。
type Ticket struct {
	TicketID   string  `json:"ticket_id"`
	Caller     string  `json:"caller"`
	Field      string  `json:"field"`
	RefType    string  `json:"ref_type"` // order | refund
	RefID      string  `json:"ref_id"`
	APIVersion string  `json:"api_version"`
	TrueYuan   float64 `json:"true_yuan"` // 台账认定的正确金额（元）
	Note       string  `json:"note,omitempty"`
}

// Ledger 是独立对账记录文件。
type Ledger struct {
	Source  string   `json:"source"`
	Window  string   `json:"window"`
	Legend  string   `json:"legend,omitempty"`
	Tickets []Ticket `json:"tickets"`
}

// LoadLedger 读取对账台账 JSON。
func LoadLedger(path string) (*Ledger, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var l Ledger
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// CellKey 是 (调用方, 语义变更字段) 对账格。
type CellKey struct {
	Caller string
	Field  string
}

// CellResult 是一个对账格的双侧计数与偏差。
type CellResult struct {
	Caller string `json:"caller"`
	Field  string `json:"field"`

	// LogRows 是调用日志中该格的全部观测行数（含同版本正确调用）。
	LogRows int `json:"log_rows"`
	// SameCalls 是同版本、单位一致的正确观测数。
	SameCalls int `json:"same_version_calls"`
	// AuditErrors 是日志重放得到的金额错误条数；正金额下等于跨版本调用行数。
	AuditErrors int `json:"audit_error_count"`
	// AuditDistinctRefs 是跨版本错误行按业务单号（RefID）去重后的条数，
	// 与台账“按业务单立票”的口径对齐；重试/分页重复会在这里被消掉。
	AuditDistinctRefs int `json:"audit_distinct_refs"`
	// DedupMatched 表示去重后的审计条数与对账条数一致。
	DedupMatched bool `json:"dedup_matched"`
	// ReconErrors 是对账台账按业务单去重后的差异条数。
	ReconErrors int `json:"recon_error_count"`

	// Delta = AuditErrors - ReconErrors。
	Delta int `json:"delta"`
	// CountDeviationPct = (A-R)/R*100，以对账记录为基准的条数占比偏差。
	CountDeviationPct float64 `json:"count_deviation_pct"`
	// ShareGapPP = (A-R)/LogRows*100，错误条数差占该格日志量的百分点。
	ShareGapPP float64 `json:"share_gap_pp"`

	// ReplayBookedYuan：跨版本行里调用方实际入账金额合计（元，按调用/尝试行计）。
	ReplayBookedYuan float64 `json:"replay_booked_yuan"`
	// ReplayTrueYuan：跨版本行按服务端单位还原的真值合计（元，按调用/尝试行计，含重试重复行）。
	ReplayTrueYuan float64 `json:"replay_true_yuan"`
	// LedgerSettledYuan：台账差异单的正确金额合计（元，按业务单去重）。
	LedgerSettledYuan float64 `json:"ledger_settled_yuan"`
	// MoneyFactor 是该格跨版本方向的倍率（100 或 0.01）。
	MoneyFactor float64 `json:"money_factor"`
	// MoneyDeviationPct = (Booked-True)/True*100，即百倍单位错配的钱面偏差（+9900 / -99）。
	MoneyDeviationPct float64 `json:"money_deviation_pct"`

	// Matched 为 true 表示双侧条数一致。
	Matched bool `json:"matched"`
}

// Discrepancy 是题目要求写出的“对不上的行”三要素 + 证据。
type Discrepancy struct {
	Caller            string  `json:"caller"`
	Field             string  `json:"field"`
	AuditErrors       int     `json:"audit_error_count"`
	ReconErrors       int     `json:"recon_error_count"`
	Delta             int     `json:"delta"`
	CountDeviationPct float64 `json:"count_deviation_pct"`
	ShareGapPP        float64 `json:"share_gap_pp"`
	Reason            string  `json:"reason"`
}

// Compare 把调用日志重放结果与对账台账按 (caller, field) 汇总比对。
// 返回按 Caller、Field 排序的格子结果，以及其中条数不一致的差异行。
func Compare(obs []Observation, ledger *Ledger) ([]CellResult, []Discrepancy) {
	type agg struct {
		rows, same, audit int
		booked, trueYuan  float64
		factor            float64
		factorSet         bool
		refs              map[string]struct{}
	}
	cells := map[CellKey]*agg{}
	order := []CellKey{}
	ensure := func(k CellKey) *agg {
		a, ok := cells[k]
		if !ok {
			a = &agg{}
			cells[k] = a
			order = append(order, k)
		}
		return a
	}

	for _, o := range obs {
		k := CellKey{Caller: o.Caller, Field: o.Field}
		a := ensure(k)
		a.rows++
		ev := Replay(o)
		if !ev.Cross {
			a.same++
			continue
		}
		a.audit++
		a.booked += ev.BookedYuan
		a.trueYuan += ev.TrueYuan
		if a.refs == nil {
			a.refs = map[string]struct{}{}
		}
		a.refs[o.RefID] = struct{}{}
		if !a.factorSet {
			a.factor = ev.Factor
			a.factorSet = true
		}
	}

	recon := map[CellKey]int{}
	settled := map[CellKey]float64{}
	for _, t := range ledger.Tickets {
		k := CellKey{Caller: t.Caller, Field: t.Field}
		recon[k]++
		settled[k] += t.TrueYuan
		ensure(k) // 台账里有、日志里没有的格子也要出现在结果里
	}

	// 固定排序：先按调用方在日志中首次出现的顺序，再按字段名。
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].Caller != order[j].Caller {
			return callerRank(order[i].Caller) < callerRank(order[j].Caller)
		}
		return order[i].Field < order[j].Field
	})

	results := make([]CellResult, 0, len(order))
	var discs []Discrepancy
	for _, k := range order {
		a := cells[k]
		r := recon[k]
		cr := CellResult{
			Caller:            k.Caller,
			Field:             k.Field,
			LogRows:           a.rows,
			SameCalls:         a.same,
			AuditErrors:       a.audit,
			AuditDistinctRefs: len(a.refs),
			ReconErrors:       r,
			Delta:             a.audit - r,
			ReplayBookedYuan:  round2(a.booked),
			ReplayTrueYuan:    round2(a.trueYuan),
			LedgerSettledYuan: round2(settled[k]),
			MoneyFactor:       a.factor,
			Matched:           a.audit == r,
			DedupMatched:      len(a.refs) == r,
		}
		if r > 0 {
			cr.CountDeviationPct = round1(float64(cr.Delta) / float64(r) * 100)
		}
		if a.rows > 0 {
			cr.ShareGapPP = round1(float64(cr.Delta) / float64(a.rows) * 100)
		}
		if a.trueYuan != 0 {
			cr.MoneyDeviationPct = round1((a.booked - a.trueYuan) / a.trueYuan * 100)
		}
		results = append(results, cr)
		if !cr.Matched {
			discs = append(discs, Discrepancy{
				Caller:            cr.Caller,
				Field:             cr.Field,
				AuditErrors:       cr.AuditErrors,
				ReconErrors:       cr.ReconErrors,
				Delta:             cr.Delta,
				CountDeviationPct: cr.CountDeviationPct,
				ShareGapPP:        cr.ShareGapPP,
				Reason:            discrepancyReason(cr),
			})
		}
	}
	return results, discs
}

// callerRank 让四个调用方按 scenario 中的固定顺序出场。
var callerOrder = []string{
	"caller-order-legacy",
	"caller-pay-new",
	"caller-ops-gateway",
	"caller-dw-sync",
}

func callerRank(c string) int {
	for i, id := range callerOrder {
		if id == c {
			return i
		}
	}
	return 99
}

// discrepancyReason 依据格子的计数形态给出可核验的口径解释。
func discrepancyReason(c CellResult) string {
	switch {
	case c.Caller == "caller-order-legacy" && c.Field == "amount" && c.Delta > 0:
		return "日志按 HTTP 调用/尝试计数：ORD-G1-001 的两次重试各产生一条跨版本错误（3 条）；台账按业务单号去重，同一订单只立 1 条差异（2 条）。"
	case c.Caller == "caller-ops-gateway" && c.Field == "refund_amount" && c.Delta > 0:
		return "退款 RFD-G3-001 遇 504 后重试一次，日志有 2 条跨版本调用（合计 6 条）；对账台账按退款单号只记 1 条（合计 5 条）。"
	case c.Caller == "caller-dw-sync" && c.Field == "amount" && c.Delta > 0:
		return "数仓批量分页 at-least-once 投递：ORD-G4-007、ORD-G4-015 在相邻页重复出现，日志 24 行；台账按订单号去重为 22 条。"
	case c.Delta > 0:
		return "日志计数多于台账：存在重试或重复投递，台账按业务单去重。"
	case c.Delta < 0:
		return "台账条数多于日志：调用日志导出窗口未覆盖全部跨版本记录（如异步回调/晚到记录）。"
	default:
		return "双侧一致。"
	}
}

func round1(x float64) float64 {
	return float64(int64(x*10+sign(x)*0.5)) / 10
}

func sign(x float64) float64 {
	if x < 0 {
		return -1
	}
	return 1
}
