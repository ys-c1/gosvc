package keysrc

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"gosvc/api"
	"gosvc/internal/idem"
	"gosvc/internal/model"
)

// Source 描述一次对账运行采用的键来源。
type Source struct {
	ID              string `json:"id"`
	Label           string `json:"label"`
	Kind            string `json:"kind"` // legacy_ts | business_rule
	BucketMS        int64  `json:"bucket_ms,omitempty"`
	RuleID          string `json:"rule_id,omitempty"`
	ExtraRoundTrips int    `json:"extra_round_trips"`
}

// TimestampMSource 题面现状：请求时间戳按毫秒原样入键。
func TimestampMSource(s *Scenario) Source {
	return Source{ID: "timestamp-ms", Label: "时间戳键（请求时间戳·毫秒，题面现状）", Kind: "legacy_ts", BucketMS: s.TimestampPrecisionMS}
}

// TimestampSecSource 常见粗粒度变体：时间戳按秒取整入键（公式有非平凡取值）。
func TimestampSecSource(s *Scenario) Source {
	return Source{ID: "timestamp-sec", Label: "时间戳键（按秒取整变体）", Kind: "legacy_ts", BucketMS: s.CoarsePrecisionMS}
}

// BusinessSources 四条业务唯一标识规则（集合大小 == Catalog 标识数 == 4）。
// Source.ID 统一用连字符（rule-order-no …），RuleID 保留目录里的下划线 ID。
func BusinessSources() []Source {
	rs := Rules()
	out := make([]Source, 0, len(rs))
	for _, r := range rs {
		id := "rule-" + strings.ReplaceAll(r.ID, "_", "-")
		out = append(out, Source{
			ID:              id,
			Label:           "业务键规则 R：" + r.Name,
			Kind:            "business_rule",
			RuleID:          r.ID,
			ExtraRoundTrips: r.ExtraRoundTrips,
		})
	}
	return out
}

// CellResult 是一个“组 × 键来源”格子的实跑汇总。
type CellResult struct {
	GroupID     string `json:"group_id"`
	GroupCode   string `json:"group_code"`
	GroupLabel  string `json:"group_label"`
	SourceID    string `json:"source_id"`
	SourceLabel string `json:"source_label"`

	Customers     int `json:"customers"`
	SubmitCalls   int `json:"submit_calls"`
	NumberFetches int `json:"number_fetches"`
	Requests      int `json:"requests"`

	CacheHits         int     `json:"cache_hits"`
	DuplicateSessions int     `json:"duplicate_sessions"`
	OrdersCreated     int     `json:"orders_created"`
	ExtraOrders       int     `json:"extra_orders"`
	Non200            int     `json:"non_200"`
	FormulaApplicable bool    `json:"formula_applicable"`
	QFormula          float64 `json:"q_formula"` // 理论重复比例
	QSample           float64 `json:"q_sample"`  // 样本间隔分布代入值
	ObservedShare     float64 `json:"observed_share"`
	DeviationPP       float64 `json:"deviation_pp"` // 实测 − 理论，百分点
	Z                 float64 `json:"z"`            // 相对二项期望的标准化偏差
}

// PairOutcome 是单个会话（两次点击）在某个格子里的实跑结果。
type PairOutcome struct {
	Customer             string   `json:"customer_id"`
	Index                int      `json:"index"`
	Key1                 string   `json:"key1"`
	Key2                 string   `json:"key2"`
	Click1CacheHit       bool     `json:"click1_cache_hit"`
	Click2CacheHit       bool     `json:"click2_cache_hit"`
	Executed             int      `json:"executed"`
	OrderIDs             []string `json:"order_ids"`
	NumberFetchedOrderNo string   `json:"number_fetched_order_no,omitempty"`
}

// OrderRecord 是订单 handler 每真正执行一次留下的台账记录。
type OrderRecord struct {
	Seq        int             `json:"seq"`
	OrderID    string          `json:"order_id"`
	Submission OrderSubmission `json:"submission"`
}

// OrderLedger 是进程内订单台账（模拟订单表）。
type OrderLedger struct {
	mu     sync.Mutex
	seq    int
	orders []OrderRecord
}

func (l *OrderLedger) add(sub OrderSubmission, tag string) OrderRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	rec := OrderRecord{
		Seq:        l.seq,
		OrderID:    fmt.Sprintf("ORD-%s-%06d", tag, l.seq),
		Submission: sub,
	}
	l.orders = append(l.orders, rec)
	return rec
}

// Snapshot 返回台账副本。
func (l *OrderLedger) Snapshot() []OrderRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]OrderRecord, len(l.orders))
	copy(out, l.orders)
	return out
}

// NumberRequest 是取号接口请求体。
type NumberRequest struct {
	GroupCode string `json:"group_code"`
	Index     int    `json:"index"`
}

// NumberResponse 是取号接口响应体。
type NumberResponse struct {
	OrderNo string `json:"order_no"`
}

// OrderCreateHandler 是 POST /orders 的处理器：每次真正执行就建一笔订单。
func OrderCreateHandler(l *OrderLedger, tag string) model.Handler {
	return func(c *model.Ctx) {
		var sub OrderSubmission
		if err := json.Unmarshal(c.Req.Body, &sub); err != nil {
			c.Abort(400)
			c.Resp.Body = []byte(`{"error":"invalid order body"}`)
			return
		}
		rec := l.add(sub, tag)
		b, _ := json.Marshal(map[string]string{"order_id": rec.OrderID})
		c.Resp.Code = 200
		c.Resp.Body = b
	}
}

// NumberIssueHandler 是 POST /orders/numbers 取号接口：确定性发号。
func NumberIssueHandler() model.Handler {
	return func(c *model.Ctx) {
		var req NumberRequest
		if err := json.Unmarshal(c.Req.Body, &req); err != nil {
			c.Abort(400)
			c.Resp.Body = []byte(`{"error":"invalid number request"}`)
			return
		}
		b, _ := json.Marshal(NumberResponse{OrderNo: FormatOrderNo(req.GroupCode, req.Index)})
		c.Resp.Code = 200
		c.Resp.Body = b
	}
}

// OrderLogRow 是订单日志的一行（一笔实际创建的订单）。
type OrderLogRow struct {
	LogSeq      int    `json:"log_seq"`
	Run         string `json:"run"`
	GroupID     string `json:"group_id"`
	GroupCode   string `json:"group_code"`
	Customer    string `json:"customer_id"`
	Click       int    `json:"click"`
	SimTSMS     int64  `json:"sim_ts_ms"`
	IdemKey     string `json:"idem_key"`
	OrderID     string `json:"order_id"`
	BizOrderNo  string `json:"biz_order_no,omitempty"`
	ContentHash string `json:"content_hash"`
	Code        int    `json:"code"`
}

// LogGroupRecon 是订单日志按组、按客户聚簇后的对账结果。
type LogGroupRecon struct {
	GroupID                 string   `json:"group_id"`
	GroupCode               string   `json:"group_code"`
	Orders                  int      `json:"orders"`
	Sessions                int      `json:"sessions"`
	DuplicateSessions       int      `json:"duplicate_sessions"`
	SingleSessions          int      `json:"single_sessions"`
	ExtraOrders             int      `json:"extra_orders"`
	Non200                  int      `json:"non_200"`
	FirstDuplicateCustomers []string `json:"first_duplicate_customers"`
}

// ReconcileOrderLog 把订单日志按 (组, 客户) 聚成会话：一个会话两行订单即重复对。
func ReconcileOrderLog(rows []OrderLogRow, groups []GroupSpec) []LogGroupRecon {
	type sess struct {
		orders int
		non200 int
	}
	byGroup := map[string]map[string]*sess{}
	order := []string{}
	for _, g := range groups {
		byGroup[g.ID] = map[string]*sess{}
		order = append(order, g.ID)
	}
	for _, r := range rows {
		sm, ok := byGroup[r.GroupID]
		if !ok {
			sm = map[string]*sess{}
			byGroup[r.GroupID] = sm
			order = append(order, r.GroupID)
		}
		s, ok := sm[r.Customer]
		if !ok {
			s = &sess{}
			sm[r.Customer] = s
		}
		s.orders++
		if r.Code != 200 {
			s.non200++
		}
	}
	out := make([]LogGroupRecon, 0, len(order))
	for _, gid := range order {
		sm := byGroup[gid]
		rec := LogGroupRecon{GroupID: gid}
		if g, ok := findGroup(groups, gid); ok {
			rec.GroupCode = g.Code
		}
		rec.Sessions = len(sm)
		for cust, s := range sm {
			rec.Orders += s.orders
			rec.Non200 += s.non200
			if s.orders >= 2 {
				rec.DuplicateSessions++
				if len(rec.FirstDuplicateCustomers) < 3 {
					rec.FirstDuplicateCustomers = append(rec.FirstDuplicateCustomers, cust)
				}
			} else {
				rec.SingleSessions++
			}
		}
		rec.ExtraOrders = rec.Orders - rec.Sessions
		out = append(out, rec)
	}
	return out
}

func findGroup(groups []GroupSpec, id string) (GroupSpec, bool) {
	for _, g := range groups {
		if g.ID == id {
			return g, true
		}
	}
	return GroupSpec{}, false
}

// Runner 持有场景，负责在真实仓库栈上跑格子。
type Runner struct {
	Scenario *Scenario
}

// NewRunner 建引擎。
func NewRunner(s *Scenario) *Runner { return &Runner{Scenario: s} }

// RunCell 在一个全新的 api.App（独立路由、中间件链、幂等表、订单台账）上
// 跑完某组全部对的两次点击，返回格子汇总、订单日志行与会话明细。
func (r *Runner) RunCell(g GroupSpec, pairs []Pair, src Source) (*CellResult, []OrderLogRow, []PairOutcome, error) {
	app, err := api.New(api.Options{
		RatePerSec: 10000, // 单格最多 3000 次调用，桶容量 10000 足够，不触发 429
		IdemTTL:    r.Scenario.IDemTTLSeconds,
		Tokens:     map[string]string{r.Scenario.Token: r.Scenario.Tenant},
	})
	if err != nil {
		return nil, nil, nil, err
	}
	ledger := &OrderLedger{}
	tag := cellTag(src.ID, g.Code)
	app.Router.Add("POST", "/orders", OrderCreateHandler(ledger, tag))
	app.Router.Add("POST", "/orders/numbers", NumberIssueHandler())

	res := &CellResult{
		GroupID:     g.ID,
		GroupCode:   g.Code,
		GroupLabel:  g.Label,
		SourceID:    src.ID,
		SourceLabel: src.Label,
		Customers:   len(pairs),
	}
	var logRows []OrderLogRow
	var outcomes []PairOutcome
	deltas := make([]int64, 0, len(pairs))

	for _, p := range pairs {
		deltas = append(deltas, p.DeltaMS)
		po := PairOutcome{Customer: p.Customer, Index: p.Index}
		orderNo := p.OrderNo

		// R1：第一次提交前先调取号接口（真实经过 鉴权+限流+请求号 中间件链）。
		if src.RuleID == "order_no" {
			body, _ := json.Marshal(NumberRequest{GroupCode: p.GroupCode, Index: p.Index})
			nr := app.Serve(&model.Req{Method: "POST", Path: "/orders/numbers", Token: r.Scenario.Token, Body: body})
			res.NumberFetches++
			if nr.Code != 200 {
				res.Non200++
			}
			var iss NumberResponse
			if json.Unmarshal(nr.Body, &iss) == nil && iss.OrderNo != "" {
				orderNo = iss.OrderNo
				po.NumberFetchedOrderNo = iss.OrderNo
			}
		}

		k1 := r.keyFor(src, p, 1, orderNo)
		k2 := r.keyFor(src, p, 2, orderNo)
		po.Key1, po.Key2 = k1, k2

		body := p.PayloadBytes()
		resp1, hit1 := app.ServeIdempotent(k1, &model.Req{Method: "POST", Path: "/orders", Token: r.Scenario.Token, Body: body})
		resp2, hit2 := app.ServeIdempotent(k2, &model.Req{Method: "POST", Path: "/orders", Token: r.Scenario.Token, Body: body})
		po.Click1CacheHit = hit1
		po.Click2CacheHit = hit2
		if resp1.Code != 200 {
			res.Non200++
		}
		if resp2.Code != 200 {
			res.Non200++
		}

		if !hit1 {
			oid := parseOrderID(resp1.Body)
			po.OrderIDs = append(po.OrderIDs, oid)
			logRows = append(logRows, OrderLogRow{
				LogSeq: len(logRows) + 1, Run: src.ID, GroupID: g.ID, GroupCode: g.Code,
				Customer: p.Customer, Click: 1, SimTSMS: p.T1MS, IdemKey: k1,
				OrderID: oid, BizOrderNo: bizOrderNo(src, orderNo), ContentHash: p.ContentHash, Code: resp1.Code,
			})
		}
		if !hit2 {
			oid := parseOrderID(resp2.Body)
			po.OrderIDs = append(po.OrderIDs, oid)
			logRows = append(logRows, OrderLogRow{
				LogSeq: len(logRows) + 1, Run: src.ID, GroupID: g.ID, GroupCode: g.Code,
				Customer: p.Customer, Click: 2, SimTSMS: p.T2MS, IdemKey: k2,
				OrderID: oid, BizOrderNo: bizOrderNo(src, orderNo), ContentHash: p.ContentHash, Code: resp2.Code,
			})
		}
		po.Executed = len(po.OrderIDs)

		if hit2 {
			res.CacheHits++
		} else {
			res.DuplicateSessions++
		}
		outcomes = append(outcomes, po)
	}

	res.SubmitCalls = 2 * len(pairs)
	res.Requests = res.SubmitCalls + res.NumberFetches
	res.OrdersCreated = len(logRows)
	res.ExtraOrders = res.OrdersCreated - len(pairs)
	if len(pairs) > 0 {
		res.ObservedShare = float64(res.DuplicateSessions) / float64(len(pairs))
	}
	res.FormulaApplicable = true
	switch src.Kind {
	case "legacy_ts":
		B := float64(src.BucketMS)
		res.QFormula = g.Interval.TheoreticalQ(B)
		res.QSample = SampleQ(deltas, B)
	default: // business_rule：同一业务标识两次点击同键，理论重复比例为 0
		res.QFormula = 0
		res.QSample = 0
	}
	res.DeviationPP = DeviationPP(res.ObservedShare, res.QFormula)
	res.Z = BinomialZ(res.DuplicateSessions, len(pairs), res.QFormula)
	return res, logRows, outcomes, nil
}

func (r *Runner) keyFor(src Source, p Pair, click int, orderNo string) string {
	switch src.ID {
	case "timestamp-ms":
		t := p.T1MS
		if click == 2 {
			t = p.T2MS
		}
		return LegacyTimestampKey(r.Scenario.Tenant, t, r.Scenario.TimestampPrecisionMS)
	case "timestamp-sec":
		t := p.T1MS
		if click == 2 {
			t = p.T2MS
		}
		return LegacyTimestampKey(r.Scenario.Tenant, t, r.Scenario.CoarsePrecisionMS)
	case "rule-order-no":
		return OrderNoKey(r.Scenario.Tenant, orderNo)
	case "rule-submit-token":
		return SubmitTokenKey(r.Scenario.Tenant, p.Customer, p.SubmitToken)
	case "rule-content-fingerprint":
		return ContentKey(r.Scenario.Tenant, p.Customer, p.ContentHash)
	case "rule-cart-id":
		return CartKey(r.Scenario.Tenant, p.CartID)
	default:
		return ""
	}
}

func bizOrderNo(src Source, orderNo string) string {
	if src.RuleID == "order_no" {
		return orderNo
	}
	return ""
}

func cellTag(sourceID, groupCode string) string {
	tag := ""
	for _, ch := range sourceID {
		if ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' {
			tag += string(ch)
		}
	}
	return tag + "-" + groupCode
}

func parseOrderID(body []byte) string {
	var resp struct {
		OrderID string `json:"order_id"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return ""
	}
	return resp.OrderID
}

// CoarsePairResult 是秒级粗键逐对实验的一条结果（每对用独立 Store，
// 隔离跨客户碰撞，纯粹检验“该对连点是否被时间戳键去重”）。
type CoarsePairResult struct {
	GroupID      string  `json:"group_id"`
	Customer     string  `json:"customer_id"`
	Index        int     `json:"index"`
	DeltaMS      int64   `json:"delta_ms"`
	PhaseMS      int64   `json:"phase_ms"`
	Key1         string  `json:"key1"`
	Key2         string  `json:"key2"`
	KeyDiverged  bool    `json:"key_diverged"`
	SecondHit    bool    `json:"second_cache_hit"`
	Executions   int     `json:"executions"`
	QConditional float64 `json:"q_conditional"`
}

// CoarseGroupSummary 是秒级实验的组级汇总与公式偏差。
type CoarseGroupSummary struct {
	GroupID          string  `json:"group_id"`
	GroupCode        string  `json:"group_code"`
	GroupLabel       string  `json:"group_label"`
	Anchor           bool    `json:"anchor"`
	AnchorIntervalMS int64   `json:"anchor_interval_ms,omitempty"`
	N                int     `json:"customers"`
	ObservedDup      int     `json:"observed_duplicate_sessions"`
	ObservedShare    float64 `json:"observed_share"`
	QFormula         float64 `json:"q_formula"`
	QSample          float64 `json:"q_sample"`
	DeviationPP      float64 `json:"deviation_pp"`
	Z                float64 `json:"z"`
	InvariantHeld    bool    `json:"invariant_dup_equals_key_diverged"`
}

// RunCoarseExperiment 对每组每对用全新 idem.Store 跑秒级时间戳键，
// 验证公式 Q=E[min(δ/B,1)] 与真实 Store 行为一致，并给出有限 N 的占比偏差。
func RunCoarseExperiment(sc *Scenario, all []Pair, bucketMS int64) ([]CoarseGroupSummary, []CoarsePairResult) {
	var summaries []CoarseGroupSummary
	var details []CoarsePairResult
	ttl := time.Duration(sc.IDemTTLSeconds) * time.Second
	for _, g := range sc.Groups {
		pairs := PairsOfGroup(all, g.ID)
		sum := CoarseGroupSummary{
			GroupID: g.ID, GroupCode: g.Code, GroupLabel: g.Label,
			Anchor: g.Anchor, N: len(pairs),
			QFormula: g.Interval.TheoreticalQ(float64(bucketMS)),
		}
		if g.Anchor && len(g.Interval.Components) == 0 && g.Interval.Kind == "fixed" {
			sum.AnchorIntervalMS = g.Interval.DeltaMS
		}
		deltas := make([]int64, 0, len(pairs))
		invOK := true
		for _, p := range pairs {
			deltas = append(deltas, p.DeltaMS)
			st := idem.New(ttl)
			calls := 0
			fn := func() *model.Resp {
				calls++
				return &model.Resp{Code: 200, Body: []byte("ok")}
			}
			k1 := LegacyTimestampKey(sc.Tenant, p.T1MS, bucketMS)
			k2 := LegacyTimestampKey(sc.Tenant, p.T2MS, bucketMS)
			_, hit1 := st.Do(k1, fn)
			_, hit2 := st.Do(k2, fn)
			diverged := k1 != k2
			if hit1 || hit2 != !diverged {
				// hit2 为 true 当且仅当键相同（未发散）
				invOK = false
			}
			if !hit2 {
				sum.ObservedDup++
			}
			details = append(details, CoarsePairResult{
				GroupID: g.ID, Customer: p.Customer, Index: p.Index,
				DeltaMS: p.DeltaMS, PhaseMS: p.PhaseMS, Key1: k1, Key2: k2,
				KeyDiverged: diverged, SecondHit: hit2, Executions: calls,
				QConditional: KeyDivergenceProbability(float64(p.DeltaMS), float64(bucketMS)),
			})
		}
		sum.QSample = SampleQ(deltas, float64(bucketMS))
		sum.ObservedShare = float64(sum.ObservedDup) / float64(len(pairs))
		sum.DeviationPP = DeviationPP(sum.ObservedShare, sum.QFormula)
		sum.Z = BinomialZ(sum.ObservedDup, len(pairs), sum.QFormula)
		sum.InvariantHeld = invOK
		summaries = append(summaries, sum)
	}
	return summaries, details
}
