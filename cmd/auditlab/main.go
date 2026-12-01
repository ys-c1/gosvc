// Command auditlab 对比鉴权/限流顺序与审计落点对审计租户列的影响。
//
// 四组链顺序 = {鉴权→限流, 限流→鉴权} × {审计在最外层, 审计在最内层}。
// 每组固定 20,000 条请求，另做 1,000 条抽样。
package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"gosvc/internal/audit"
	"gosvc/internal/model"
	"gosvc/internal/mw"
)

const (
	tenantsCount = 4
	perTenant    = 5000
	sampleSize   = 1000
	// 31.25ms 的固定到达网格：每租户桶每次请求补充 0.3125 个令牌，
	// 匿名共享桶按 4 个租户的总额度配置，每次请求补充 1.25 个令牌。
	// 两者“补充量/需求”之比同为 0.3125，因此放行数与拒绝数逐条对齐。
	requestInterval = 31250 * time.Microsecond
	perTenantPerSec = 10
	aggregatePerSec = tenantsCount * perTenantPerSec // 40
)

var (
	baseTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	tenants  = []string{"acme", "globex", "initech", "umbrella"}
)

type simClock struct{ t time.Time }

func (c *simClock) Now() time.Time { return c.t }
func (c *simClock) Advance(d time.Duration) {
	c.t = c.t.Add(d)
}

type scenario struct {
	Name        string
	AuthFirst   bool
	AuditOuter  bool
	LimitPerSec int
	Order       string
	AuditPos    string
	Note        string
}

type scheduled struct {
	req     *model.Req
	advance time.Duration
}

type runResult struct {
	Scenario        scenario
	Status          map[int]int
	Total           int
	Rejected        int
	AuditRows       int
	Coverage        float64
	Rows            []audit.Record
	Samples         []audit.Record
	NullFull        map[audit.Column]float64
	NullSample      map[audit.Column]float64
	NullDeviation   map[audit.Column]float64
	NullTenantBySt  map[int]int
	NullTenantByStg map[string]int
	BillingCost     map[string]int
	AuditAttributed map[string]int
	BillingShare    map[string]float64
	AuditShare      map[string]float64
	ShareDeviation  map[string]float64
	AttributedTotal int
	BillingTotal    int
	RawRollup       []audit.TenantRollup
	BackfillRollup  []audit.TenantRollup
	BackfillFilled  int
	NullAfter       map[audit.Column]float64
	NullAfterCount  map[audit.Column]int
}

func main() {
	outDir := "artifacts/audit_order"
	if len(os.Args) > 1 {
		outDir = os.Args[1]
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mkdir:", err)
		os.Exit(1)
	}

	scenarios := []scenario{
		{
			Name: "A-authfirst-auditouter", AuthFirst: true, AuditOuter: true,
			LimitPerSec: perTenantPerSec, Order: "鉴权→限流", AuditPos: "最外层",
			Note: "每租户 10 rps；审计包住整条链，所有请求落一行",
		},
		{
			Name: "B-limitfirst-auditouter", AuthFirst: false, AuditOuter: true,
			LimitPerSec: aggregatePerSec, Order: "限流→鉴权", AuditPos: "最外层",
			Note: "匿名桶按 4 个租户的总额度 40 rps 配置；审计包住整条链",
		},
		{
			Name: "C-authfirst-auditinner", AuthFirst: true, AuditOuter: false,
			LimitPerSec: perTenantPerSec, Order: "鉴权→限流", AuditPos: "最内层",
			Note: "每租户 10 rps；审计只记录通过两层的请求",
		},
		{
			Name: "D-limitfirst-auditinner", AuthFirst: false, AuditOuter: false,
			LimitPerSec: aggregatePerSec, Order: "限流→鉴权", AuditPos: "最内层",
			Note: "匿名桶 40 rps；审计只记录通过两层的请求",
		},
	}

	results := make([]*runResult, 0, len(scenarios))
	for _, sc := range scenarios {
		results = append(results, run(sc))
	}

	if err := writeJSON(filepath.Join(outDir, "state.json"), results); err != nil {
		fmt.Fprintln(os.Stderr, "state.json:", err)
		os.Exit(1)
	}
	if err := writeNullCSV(filepath.Join(outDir, "null_rates.csv"), results); err != nil {
		fmt.Fprintln(os.Stderr, "null_rates.csv:", err)
		os.Exit(1)
	}
	if err := writeBillingCSV(filepath.Join(outDir, "billing_vs_audit.csv"), results); err != nil {
		fmt.Fprintln(os.Stderr, "billing_vs_audit.csv:", err)
		os.Exit(1)
	}
	if err := writeSamples(filepath.Join(outDir, "samples.jsonl"), results); err != nil {
		fmt.Fprintln(os.Stderr, "samples.jsonl:", err)
		os.Exit(1)
	}
	if err := writeSampleExcerpt(filepath.Join(outDir, "sample_excerpt.md"), results); err != nil {
		fmt.Fprintln(os.Stderr, "sample_excerpt.md:", err)
		os.Exit(1)
	}
	if err := writeTenantRollup(filepath.Join(outDir, "tenant_rollup.csv"), results, false); err != nil {
		fmt.Fprintln(os.Stderr, "tenant_rollup.csv:", err)
		os.Exit(1)
	}
	if err := writeTenantRollup(filepath.Join(outDir, "backfill_rollup.csv"), results, true); err != nil {
		fmt.Fprintln(os.Stderr, "backfill_rollup.csv:", err)
		os.Exit(1)
	}
	if err := writeBackfillEffect(filepath.Join(outDir, "backfill_effect.csv"), results); err != nil {
		fmt.Fprintln(os.Stderr, "backfill_effect.csv:", err)
		os.Exit(1)
	}
	if err := writeSampleFocus(filepath.Join(outDir, "sample_focus.md"), results); err != nil {
		fmt.Fprintln(os.Stderr, "sample_focus.md:", err)
		os.Exit(1)
	}

	printSummary(results)
	if err := checkInvariants(results); err != nil {
		fmt.Fprintln(os.Stderr, "INVARIANT FAILED:", err)
		os.Exit(1)
	}
}

func run(sc scenario) *runResult {
	tokens := map[string]string{}
	for _, t := range tenants {
		tokens["tok-"+t] = t
	}

	clock := &simClock{t: baseTime}
	rec := audit.NewRecorder(clock.Now)
	handler := func(c *model.Ctx) { c.Resp.Body = []byte("ok") }

	chainParts := []model.Middleware{mw.Recover(), mw.RequestID()}
	if sc.AuditOuter {
		chainParts = append(chainParts, rec.Middleware())
	}
	if sc.AuthFirst {
		chainParts = append(chainParts, mw.TenantAuth(tokens), mw.RateLimitWithClock(sc.LimitPerSec, clock.Now))
	} else {
		chainParts = append(chainParts, mw.RateLimitWithClock(sc.LimitPerSec, clock.Now), mw.TenantAuth(tokens))
	}
	if !sc.AuditOuter {
		chainParts = append(chainParts, rec.Middleware())
	}
	chain := mw.Chain(handler, chainParts...)

	schedule := buildSchedule(tenants)
	res := &runResult{
		Scenario:        sc,
		Status:          map[int]int{},
		BillingCost:     map[string]int{},
		AuditAttributed: map[string]int{},
		BillingShare:    map[string]float64{},
		AuditShare:      map[string]float64{},
		ShareDeviation:  map[string]float64{},
		NullTenantBySt:  map[int]int{},
		NullTenantByStg: map[string]int{},
	}

	for _, s := range schedule {
		if s.advance > 0 {
			clock.Advance(s.advance)
		}
		c := model.NewCtx(s.req)
		chain(c)
		res.Status[c.Resp.Code]++
		res.Total++
		if c.Resp.Code != 200 {
			res.Rejected++
		}
	}

	res.Rows = rec.Records()
	res.AuditRows = len(res.Rows)
	res.Coverage = float64(res.AuditRows) / float64(res.Total)
	res.Samples = sampleRecords(res.Rows, sampleSize)

	res.NullFull = nullRates(res.Rows)
	res.NullSample = nullRates(res.Samples)
	res.NullDeviation = map[audit.Column]float64{}
	for _, col := range audit.Schema {
		res.NullDeviation[col] = (res.NullSample[col] - res.NullFull[col]) * 100
	}

	for _, r := range res.Rows {
		if r.TenantID == "" {
			res.NullTenantBySt[r.Status]++
			res.NullTenantByStg[r.AuthState+"/"+r.DecisionStage]++
		}
		if r.Status == 200 && r.BillingTenant != "" {
			res.BillingCost[r.BillingTenant] += r.CostUnits
			res.BillingTotal += r.CostUnits
		}
		if r.TenantID != "" {
			res.AuditAttributed[r.TenantID]++
			res.AttributedTotal++
		}
	}

	for _, t := range tenants {
		if res.BillingTotal > 0 {
			res.BillingShare[t] = float64(res.BillingCost[t]) * 100 / float64(res.BillingTotal)
		}
		if res.AttributedTotal > 0 {
			res.AuditShare[t] = float64(res.AuditAttributed[t]) * 100 / float64(res.AttributedTotal)
		}
		res.ShareDeviation[t] = res.AuditShare[t] - res.BillingShare[t]
	}

	// 旁路身份表：实验里用 req_id 关联调度时的令牌租户，模拟生产中
	// 边缘访问日志 / 令牌注册表按请求号回填身份。限流在前时 429 行
	// 没经过 TenantAuth，但请求自带 token，旁路仍能还原真实租户。
	identityByReqID := map[string]string{}
	for k, s := range schedule {
		if t, ok := tokens[s.req.Token]; ok {
			identityByReqID[strconv.Itoa(k+1)] = t
		}
	}
	res.RawRollup = audit.RollupByTenant(res.Rows)
	backfilled := append([]audit.Record(nil), res.Rows...)
	res.BackfillFilled = audit.BackfillTenantColumns(backfilled, func(r audit.Record) (string, string, string, string, bool) {
		t, ok := identityByReqID[r.ReqID]
		if !ok {
			return "", "", "", "", false
		}
		return t, "backfill:reqid_join", t, t, true
	})
	res.BackfillRollup = audit.RollupByTenant(backfilled)
	res.NullAfter = nullRates(backfilled)
	res.NullAfterCount = map[audit.Column]int{}
	for _, col := range audit.Schema {
		res.NullAfterCount[col] = audit.NullCount(backfilled, col)
	}
	return res
}

func buildSchedule(tenants []string) []scheduled {
	var out []scheduled
	// 4 个租户在同一时刻轮转到达，每“轮”推进一次时钟（31.25ms）。
	// 每租户每轮 1 条请求，桶每轮补充 0.3125 个令牌；
	// 匿名共享桶每轮被 4 条请求共用一个时刻，首条补充 1.25 个令牌后三条不补充，
	// 折合每条请求同样是 0.3125 个令牌，两种配置逐请求对齐。
	for i := 0; i < perTenant; i++ {
		for j, tenant := range tenants {
			advance := time.Duration(0)
			if j == 0 {
				advance = requestInterval
			}
			out = append(out, scheduled{
				req:     &model.Req{Method: "POST", Path: "/work", Token: "tok-" + tenant},
				advance: advance,
			})
		}
	}
	return out
}

func nullRates(recs []audit.Record) map[audit.Column]float64 {
	out := make(map[audit.Column]float64, len(audit.Schema))
	for _, col := range audit.Schema {
		out[col] = audit.NullRate(recs, col)
	}
	return out
}

func sampleRecords(recs []audit.Record, n int) []audit.Record {
	if len(recs) <= n {
		return append([]audit.Record(nil), recs...)
	}
	seen := map[int]bool{}
	out := make([]audit.Record, 0, n)
	x := uint64(0x2545F4914F6CDD1D)
	for len(out) < n {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		i := int(x % uint64(len(recs)))
		if seen[i] {
			continue
		}
		seen[i] = true
		out = append(out, recs[i])
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

func checkInvariants(results []*runResult) error {
	var a, b *runResult
	for _, r := range results {
		switch r.Scenario.Name {
		case "A-authfirst-auditouter":
			a = r
		case "B-limitfirst-auditouter":
			b = r
		}
	}
	if a == nil || b == nil {
		return fmt.Errorf("缺少 A/B 结果")
	}
	if a.Rejected != b.Rejected {
		return fmt.Errorf("总拒绝数不相等: A=%d B=%d", a.Rejected, b.Rejected)
	}
	if a.BillingTotal != b.BillingTotal {
		return fmt.Errorf("计费总量不相等: A=%d B=%d", a.BillingTotal, b.BillingTotal)
	}
	for _, col := range audit.TenantAggregationColumns {
		if a.NullFull[col] != 0 {
			return fmt.Errorf("A 的 %s 空值率应为 0，实为 %.4f", col, a.NullFull[col])
		}
	}
	if b.NullTenantBySt[429] != b.Rejected {
		return fmt.Errorf("B 的租户空值行应全部是 429: null429=%d rejected=%d", b.NullTenantBySt[429], b.Rejected)
	}
	if !audit.SameColumnSet(audit.BackfillColumns(), audit.AggregateColumns()) {
		return fmt.Errorf("补齐列集与聚合列集不相等")
	}
	// 回填演示不变量：B 的空租户块恰好等于全部 429；用旁路身份回填后，
	// 四个租户维度列空值归零，聚合不再出现空租户桶，总行数仍是 20,000。
	if b.BackfillFilled != b.Rejected {
		return fmt.Errorf("B 回填行数应为 %d，实为 %d", b.Rejected, b.BackfillFilled)
	}
	for _, col := range audit.TenantAggregationColumns {
		if b.NullAfterCount[col] != 0 {
			return fmt.Errorf("B 回填后 %s 仍有 %d 个空值", col, b.NullAfterCount[col])
		}
	}
	var unknown int
	for _, roll := range b.RawRollup {
		if roll.TenantID == "" {
			unknown = roll.Requests
		}
	}
	if unknown != b.Rejected {
		return fmt.Errorf("B 原始聚合的空租户未归属桶应为 %d，实为 %d", b.Rejected, unknown)
	}
	var bfTotal int
	for _, roll := range b.BackfillRollup {
		if roll.TenantID == "" {
			return fmt.Errorf("B 回填后不应再有空租户聚合桶")
		}
		bfTotal += roll.Requests
	}
	if bfTotal != b.Total {
		return fmt.Errorf("B 回填后聚合总行数应为 %d，实为 %d", b.Total, bfTotal)
	}
	if a.BackfillFilled != 0 {
		return fmt.Errorf("A 的租户列全满，回填行数应为 0，实为 %d", a.BackfillFilled)
	}
	return nil
}

func writeJSON(path string, results []*runResult) error {
	type out struct {
		Scenario        string             `json:"scenario"`
		Order           string             `json:"order"`
		AuditPosition   string             `json:"audit_position"`
		LimitPerSec     int                `json:"limit_per_sec"`
		LimitKey        string             `json:"limit_key"`
		Note            string             `json:"note"`
		Total           int                `json:"total"`
		Status          map[string]int     `json:"status"`
		Rejected        int                `json:"rejected"`
		AuditRows       int                `json:"audit_rows"`
		CoveragePct     float64            `json:"coverage_pct"`
		NullFullPct     map[string]float64 `json:"null_full_pct"`
		NullSamplePct   map[string]float64 `json:"null_sample_pct"`
		NullDeviationPP map[string]float64 `json:"null_sample_deviation_pp"`
		NullTenantBySt  map[string]int     `json:"null_tenant_rows_by_status"`
		NullTenantByStg map[string]int     `json:"null_tenant_rows_by_stage"`
		BillingCost     map[string]int     `json:"billing_cost"`
		BillingTotal    int                `json:"billing_total"`
		AuditAttributed map[string]int     `json:"audit_attributed"`
		AttributedTotal int                `json:"audit_attributed_total"`
		BillingSharePct map[string]float64 `json:"billing_share_pct"`
		AuditSharePct   map[string]float64 `json:"audit_share_pct"`
		ShareDeviation  map[string]float64 `json:"share_deviation_pp"`
	}
	outs := make([]out, 0, len(results))
	for _, r := range results {
		status := map[string]int{}
		for k, v := range r.Status {
			status[strconv.Itoa(k)] = v
		}
		nf := map[string]float64{}
		ns := map[string]float64{}
		nd := map[string]float64{}
		for _, col := range audit.Schema {
			nf[string(col)] = r.NullFull[col] * 100
			ns[string(col)] = r.NullSample[col] * 100
			nd[string(col)] = r.NullDeviation[col]
		}
		nst := map[string]int{}
		for k, v := range r.NullTenantBySt {
			nst[strconv.Itoa(k)] = v
		}
		key := "tenant"
		if !r.Scenario.AuthFirst {
			key = "anonymous"
		}
		outs = append(outs, out{
			Scenario: r.Scenario.Name, Order: r.Scenario.Order, AuditPosition: r.Scenario.AuditPos,
			LimitPerSec: r.Scenario.LimitPerSec, LimitKey: key, Note: r.Scenario.Note,
			Total: r.Total, Status: status, Rejected: r.Rejected,
			AuditRows: r.AuditRows, CoveragePct: r.Coverage * 100,
			NullFullPct: nf, NullSamplePct: ns, NullDeviationPP: nd,
			NullTenantBySt: nst, NullTenantByStg: r.NullTenantByStg,
			BillingCost: r.BillingCost, BillingTotal: r.BillingTotal,
			AuditAttributed: r.AuditAttributed, AttributedTotal: r.AttributedTotal,
			BillingSharePct: r.BillingShare, AuditSharePct: r.AuditShare,
			ShareDeviation: r.ShareDeviation,
		})
	}
	b, err := json.MarshalIndent(outs, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func writeNullCSV(path string, results []*runResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	_ = w.Write([]string{"scenario", "order", "audit_position", "column", "null_full_pct", "null_sample_pct", "sample_deviation_pp", "over_10pct"})
	for _, r := range results {
		for _, col := range audit.Schema {
			full := r.NullFull[col] * 100
			sample := r.NullSample[col] * 100
			over := "no"
			if full > 10 {
				over = "yes"
			}
			_ = w.Write([]string{
				r.Scenario.Name, r.Scenario.Order, r.Scenario.AuditPos, string(col),
				fmt.Sprintf("%.4f", full), fmt.Sprintf("%.4f", sample),
				fmt.Sprintf("%.4f", r.NullDeviation[col]), over,
			})
		}
	}
	return w.Error()
}

func writeBillingCSV(path string, results []*runResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	_ = w.Write([]string{"scenario", "order", "audit_position", "tenant", "billing_cost", "audit_attributed", "billing_share_pct", "audit_share_pct", "share_deviation_pp"})
	for _, r := range results {
		for _, t := range tenants {
			_ = w.Write([]string{
				r.Scenario.Name, r.Scenario.Order, r.Scenario.AuditPos, t,
				strconv.Itoa(r.BillingCost[t]), strconv.Itoa(r.AuditAttributed[t]),
				fmt.Sprintf("%.4f", r.BillingShare[t]), fmt.Sprintf("%.4f", r.AuditShare[t]),
				fmt.Sprintf("%.4f", r.ShareDeviation[t]),
			})
		}
	}
	return w.Error()
}

func writeSamples(path string, results []*runResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, r := range results {
		for _, rec := range r.Samples {
			row := map[string]string{
				"scenario":       r.Scenario.Name,
				"order":          r.Scenario.Order,
				"audit_position": r.Scenario.AuditPos,
			}
			for _, col := range audit.Schema {
				row[string(col)] = rec.Value(col)
			}
			if err := enc.Encode(row); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeSampleExcerpt(path string, results []*runResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fmt.Fprintln(f, "| 组 | seq | req_id | status | auth_state | decision_stage | tenant_id | tenant_source | policy_key | bucket_key | billing_tenant | cost_units |")
	fmt.Fprintln(f, "|---|---|---|---|---|---|---|---|---|---|---|---|")
	for _, r := range results {
		var picks []audit.Record
		seen := map[string]bool{}
		for _, rec := range r.Rows {
			key := fmt.Sprintf("%d/%s", rec.Status, rec.TenantID)
			if len(picks) >= 4 || seen[key] {
				continue
			}
			seen[key] = true
			picks = append(picks, rec)
		}
		for _, rec := range picks {
			fmt.Fprintf(f, "| %s | %d | %s | %d | %s | %s | %s | %s | %s | %s | %s | %d |\n",
				r.Scenario.Name, rec.Seq, rec.ReqID, rec.Status, rec.AuthState, rec.DecisionStage,
				showNull(rec.TenantID), showNull(rec.TenantSource), showNull(rec.PolicyKey),
				showNull(rec.BucketKey), showNull(rec.BillingTenant), rec.CostUnits)
		}
	}
	return nil
}

func showNull(s string) string {
	if s == "" {
		return "NULL"
	}
	return s
}

// writeTenantRollup 输出按租户四维度列聚合的结果；backfilled=true 时
// 用旁路身份补齐后的行，否则用审计表原始记录。
func writeTenantRollup(path string, results []*runResult, backfilled bool) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	stage := "raw"
	if backfilled {
		stage = "backfilled"
	}
	_ = w.Write([]string{"scenario", "order", "audit_position", "rollup_stage",
		"tenant_id", "tenant_source", "policy_key", "billing_tenant",
		"requests", "allowed_200", "rejected_non200"})
	for _, r := range results {
		rolls := r.RawRollup
		if backfilled {
			rolls = r.BackfillRollup
		}
		for _, roll := range rolls {
			_ = w.Write([]string{
				r.Scenario.Name, r.Scenario.Order, r.Scenario.AuditPos, stage,
				roll.TenantID, roll.TenantSource, roll.PolicyKey, roll.BillingTenant,
				strconv.Itoa(roll.Requests), strconv.Itoa(roll.Allowed), strconv.Itoa(roll.Rejected),
			})
		}
	}
	return w.Error()
}

// writeBackfillEffect 逐列记录四个租户维度列在回填前后的空值行数/空值率。
func writeBackfillEffect(path string, results []*runResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	_ = w.Write([]string{"scenario", "order", "column", "null_rows_before", "null_rows_after",
		"null_pct_before", "null_pct_after", "filled_rows"})
	for _, r := range results {
		for _, col := range audit.TenantAggregationColumns {
			before := audit.NullCount(r.Rows, col)
			after := r.NullAfterCount[col]
			_ = w.Write([]string{
				r.Scenario.Name, r.Scenario.Order, string(col),
				strconv.Itoa(before), strconv.Itoa(after),
				fmt.Sprintf("%.4f", r.NullFull[col]*100),
				fmt.Sprintf("%.4f", r.NullAfter[col]*100),
				strconv.Itoa(r.BackfillFilled),
			})
		}
	}
	return w.Error()
}

// focusPicks 从全量审计行里挑出能说明顺序效应的代表行：
// 前两条 200 放行行 + 前四条非 200 决策行（含 B 组的 NULL 租户 429
// 与 A 组已鉴权的 429），按 Seq 排序返回。
func focusPicks(recs []audit.Record) []audit.Record {
	var ok, denied []audit.Record
	for _, r := range recs {
		if r.Status == 200 && len(ok) < 2 {
			ok = append(ok, r)
		}
		if r.Status != 200 && len(denied) < 4 {
			denied = append(denied, r)
		}
	}
	picks := append(append([]audit.Record{}, ok...), denied...)
	sort.Slice(picks, func(i, j int) bool { return picks[i].Seq < picks[j].Seq })
	return picks
}

// writeSampleFocus 生成每组的焦点样本表，专门把 NULL 租户行摊开。
func writeSampleFocus(path string, results []*runResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fmt.Fprintln(f, "# 焦点日志样本（每组 20,000 条全量中的代表行；1,000 条随机抽样见 samples.jsonl）")
	fmt.Fprintln(f)
	fmt.Fprintln(f, "选取规则：每组前 2 条 200 放行行 + 前 4 条非 200 决策行；`NULL` 表示审计表该列为空。")
	for _, r := range results {
		fmt.Fprintf(f, "\n## %s — %s / 审计%s\n\n", r.Scenario.Name, r.Scenario.Order, r.Scenario.AuditPos)
		fmt.Fprintln(f, "| seq | req_id | status | auth_state | decision | decision_stage | tenant_id | tenant_source | policy_key | bucket_key | billing_tenant | cost_units |")
		fmt.Fprintln(f, "|---|---|---|---|---|---|---|---|---|---|---|---|")
		picks := focusPicks(r.Rows)
		for _, rec := range picks {
			fmt.Fprintf(f, "| %d | %s | %d | %s | %s | %s | %s | %s | %s | %s | %s | %d |\n",
				rec.Seq, rec.ReqID, rec.Status, rec.AuthState, rec.Decision, rec.DecisionStage,
				mdNull(rec.TenantID), mdNull(rec.TenantSource), mdNull(rec.PolicyKey),
				mdNull(rec.BucketKey), mdNull(rec.BillingTenant), rec.CostUnits)
		}
		if r.Scenario.AuditOuter {
			fmt.Fprintf(f, "\n本组审计行数 %d / 20,000（覆盖率 %.2f%%）；其中租户列为空 %d 行，全部为 status=429、stage=rate_limit。\n",
				r.AuditRows, r.Coverage*100, r.NullTenantBySt[429])
		} else {
			fmt.Fprintf(f, "\n本组审计只落在链最内层：仅 %d 条通过鉴权+限流的请求落行（覆盖率 %.2f%%）；%d 条 429 在到达审计中间件之前被终止，审计表中根本没有这些行。\n",
				r.AuditRows, r.Coverage*100, r.Rejected)
		}
	}
	return nil
}

func mdNull(s string) string {
	if s == "" {
		return "**NULL**"
	}
	return s
}

func printSummary(results []*runResult) {
	fmt.Println("scenario,order,audit,status200,status429,rejected,audit_rows,coverage%,attributed_total,billing_total")
	for _, r := range results {
		fmt.Printf("%s,%s,%s,%d,%d,%d,%d,%.2f,%d,%d\n",
			r.Scenario.Name, r.Scenario.Order, r.Scenario.AuditPos,
			r.Status[200], r.Status[429], r.Rejected, r.AuditRows, r.Coverage*100,
			r.AttributedTotal, r.BillingTotal)
	}
	fmt.Println()
	fmt.Println("tenant-column null rates (full / sample / sample deviation pp):")
	for _, r := range results {
		fmt.Printf("%s: ", r.Scenario.Name)
		for _, col := range audit.TenantAggregationColumns {
			fmt.Printf("%s=%.2f%%/%.2f%%(%+.2fpp) ", col,
				r.NullFull[col]*100, r.NullSample[col]*100, r.NullDeviation[col])
		}
		fmt.Println()
	}
	fmt.Println()
	fmt.Println("null-tenant rows by status:")
	for _, r := range results {
		fmt.Printf("%s: %v stages=%v\n", r.Scenario.Name, r.NullTenantBySt, r.NullTenantByStg)
	}
	fmt.Println()
	fmt.Println("backfill via req_id identity join:")
	for _, r := range results {
		fmt.Printf("%s: filled=%d raw_rollup_groups=%d backfilled_rollup_groups=%d null_after_tenant_id=%d\n",
			r.Scenario.Name, r.BackfillFilled, len(r.RawRollup), len(r.BackfillRollup), r.NullAfterCount[audit.ColTenantID])
	}
}
