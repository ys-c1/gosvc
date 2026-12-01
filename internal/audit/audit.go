// Package audit 记录每次请求的审计行，并给出按租户聚合所需的列集。
//
// 审计表面向两类下游：计费（按租户计量）与审计（按租户追溯）。
// 其中四个列由“租户是否已解析”决定，是迁移后必须补齐的租户维度列：
// tenant_id、tenant_source、policy_key、billing_tenant。
// 按租户聚合时读取的维度列恰好也是这四个（度量列另计）。
package audit

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gosvc/internal/model"
)

// Column 是审计表列名。
type Column string

const (
	ColSeq           Column = "seq"
	ColReqID         Column = "req_id"
	ColTenantID      Column = "tenant_id"
	ColTenantSource  Column = "tenant_source"
	ColAuthState     Column = "auth_state"
	ColPolicyKey     Column = "policy_key"
	ColBucketKey     Column = "bucket_key"
	ColBillingTenant Column = "billing_tenant"
	ColDecision      Column = "decision"
	ColDecisionStage Column = "decision_stage"
	ColStatus        Column = "status"
	ColCostUnits     Column = "cost_units"
	ColAtMS          Column = "at_ms"
	ColMinute        Column = "minute"
)

// Schema 是审计表的完整列序。
var Schema = []Column{
	ColSeq, ColReqID,
	ColTenantID, ColTenantSource, ColAuthState, ColPolicyKey, ColBucketKey, ColBillingTenant,
	ColDecision, ColDecisionStage, ColStatus, ColCostUnits, ColAtMS, ColMinute,
}

// TenantAggregationColumns 是按租户聚合时读取的全部维度列，也是迁移后必须补齐的列。
// 聚合查询与补齐列集都从这一个切片派生，避免两处漂移。
var TenantAggregationColumns = []Column{
	ColTenantID, ColTenantSource, ColPolicyKey, ColBillingTenant,
}

// BackfillColumns 返回迁移后必须补齐的列（副本，防止调用方改写）。
func BackfillColumns() []Column { return cloneColumns(TenantAggregationColumns) }

// AggregateColumns 返回按租户聚合读取的维度列（副本）。
func AggregateColumns() []Column { return cloneColumns(TenantAggregationColumns) }

// TenantRollupSQL 返回按租户聚合的查询。SELECT 与 GROUP BY 的维度列
// 都取自 TenantAggregationColumns，度量列不参与分组。
func TenantRollupSQL() string {
	cols := make([]string, len(TenantAggregationColumns))
	for i, c := range TenantAggregationColumns {
		cols[i] = string(c)
	}
	joined := strings.Join(cols, ", ")
	return "SELECT " + joined + ", COUNT(*) AS requests, " +
		"COUNT(*) FILTER (WHERE status = 200) AS allowed, " +
		"COUNT(*) FILTER (WHERE status <> 200) AS rejected " +
		"FROM audit_log GROUP BY " + joined
}

// GroupByColumns 从 TenantRollupSQL 里解出 GROUP BY 的列，供测试核对。
func GroupByColumns(sql string) []Column {
	const marker = "GROUP BY "
	i := strings.LastIndex(sql, marker)
	if i < 0 {
		return nil
	}
	rest := strings.TrimSpace(sql[i+len(marker):])
	var out []Column
	for _, part := range strings.Split(rest, ",") {
		out = append(out, Column(strings.TrimSpace(part)))
	}
	return out
}

func cloneColumns(in []Column) []Column { return append([]Column(nil), in...) }

// SameColumnSet 比较两个列集合是否相等（忽略顺序与重复）。
func SameColumnSet(a, b []Column) bool {
	sa, sb := sortedSet(a), sortedSet(b)
	if len(sa) != len(sb) {
		return false
	}
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}

func sortedSet(cols []Column) []Column {
	set := map[Column]bool{}
	out := make([]Column, 0, len(cols))
	for _, c := range cols {
		if !set[c] {
			set[c] = true
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Record 是一行审计。
type Record struct {
	Seq           int64
	ReqID         string
	TenantID      string
	TenantSource  string
	AuthState     string // authenticated / invalid_token / not_reached
	PolicyKey     string
	BucketKey     string // 限流桶键；tenant 桶为租户名，匿名为 anonymous
	BillingTenant string
	Decision      string // allow / rate_limited / unauthorized
	DecisionStage string // auth / rate_limit / handler
	Status        int
	CostUnits     int
	AtMS          int64
	Minute        int
}

// Value 按列名取值，空串表示 NULL。
func (r Record) Value(col Column) string {
	switch col {
	case ColSeq:
		return strconv.FormatInt(r.Seq, 10)
	case ColReqID:
		return r.ReqID
	case ColTenantID:
		return r.TenantID
	case ColTenantSource:
		return r.TenantSource
	case ColAuthState:
		return r.AuthState
	case ColPolicyKey:
		return r.PolicyKey
	case ColBucketKey:
		return r.BucketKey
	case ColBillingTenant:
		return r.BillingTenant
	case ColDecision:
		return r.Decision
	case ColDecisionStage:
		return r.DecisionStage
	case ColStatus:
		return strconv.Itoa(r.Status)
	case ColCostUnits:
		return strconv.Itoa(r.CostUnits)
	case ColAtMS:
		return strconv.FormatInt(r.AtMS, 10)
	case ColMinute:
		return strconv.Itoa(r.Minute)
	default:
		return ""
	}
}

// NullRate 返回某列的空值率（0..1）。
func NullRate(recs []Record, col Column) float64 {
	if len(recs) == 0 {
		return 0
	}
	n := 0
	for _, r := range recs {
		if r.Value(col) == "" {
			n++
		}
	}
	return float64(n) / float64(len(recs))
}

// Recorder 收集审计行。now 由调用方注入，实验中可用虚拟时钟。
type Recorder struct {
	mu    sync.Mutex
	seq   int64
	start time.Time
	now   func() time.Time
	recs  []Record
}

// NewRecorder 建记录器。
func NewRecorder(now func() time.Time) *Recorder {
	return &Recorder{start: now(), now: now}
}

// Middleware 位于链最外层：无论内层是 401、429 还是 200，都落一行审计。
func (r *Recorder) Middleware() model.Middleware {
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			next(c)
			r.record(c)
		}
	}
}

func (r *Recorder) record(c *model.Ctx) {
	auth := c.Get("auth")
	limiter := c.Get("limiter")
	status := c.Resp.Code

	authState := "not_reached"
	switch auth {
	case "ok":
		authState = "authenticated"
	case "invalid":
		authState = "invalid_token"
	}

	decision, stage := "allow", "handler"
	switch {
	case limiter == "deny":
		decision, stage = "rate_limited", "rate_limit"
	case auth == "invalid":
		decision, stage = "unauthorized", "auth"
	case status >= 500:
		decision, stage = "error", "handler"
	}

	tenant := c.Req.Tenant
	tenantSource, policyKey, billingTenant := "", "", ""
	if auth == "ok" {
		tenantSource = c.Get("tenant_source")
		if tenantSource == "" {
			tenantSource = "token"
		}
		policyKey = tenant
		billingTenant = tenant
	}
	bucketKey := c.Get("bucket_key")

	cost := 0
	if status == 200 {
		cost = 1
	}

	at := r.now()
	rec := Record{
		ReqID:         c.Get("req_id"),
		TenantID:      tenant,
		TenantSource:  tenantSource,
		AuthState:     authState,
		PolicyKey:     policyKey,
		BucketKey:     bucketKey,
		BillingTenant: billingTenant,
		Decision:      decision,
		DecisionStage: stage,
		Status:        status,
		CostUnits:     cost,
		AtMS:          at.Sub(r.start).Milliseconds(),
		Minute:        int(at.Sub(r.start) / time.Minute),
	}

	r.mu.Lock()
	r.seq++
	rec.Seq = r.seq
	r.recs = append(r.recs, rec)
	r.mu.Unlock()
}

// Records 返回已记录的审计行（副本）。
func (r *Recorder) Records() []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Record(nil), r.recs...)
}

// Reset 丢弃已记录的行并把序号归零；实验里用来隔离预热流量。
func (r *Recorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq = 0
	r.recs = nil
	r.start = r.now()
}

// rollupKey 的四个字段与 TenantAggregationColumns 一一对应。
type rollupKey struct {
	TenantID      string
	TenantSource  string
	PolicyKey     string
	BillingTenant string
}

// TenantRollup 是按租户聚合的一行，只读取 TenantAggregationColumns 中的列。
type TenantRollup struct {
	TenantID      string
	TenantSource  string
	PolicyKey     string
	BillingTenant string
	Requests      int
	Allowed       int
	Rejected      int
}

// RollupByTenant 按租户维度聚合。空租户归入一个显式的“未归属”桶，
// 以便把迁移前后的口径差直接暴露出来。分组键与 TenantAggregationColumns 一一对应。
func RollupByTenant(recs []Record) []TenantRollup {
	idx := map[rollupKey]int{}
	var out []TenantRollup
	for _, r := range recs {
		key := rollupKey{r.TenantID, r.TenantSource, r.PolicyKey, r.BillingTenant}
		i, ok := idx[key]
		if !ok {
			i = len(out)
			idx[key] = i
			out = append(out, TenantRollup{
				TenantID: r.TenantID, TenantSource: r.TenantSource,
				PolicyKey: r.PolicyKey, BillingTenant: r.BillingTenant,
			})
		}
		out[i].Requests++
		if r.Status == 200 {
			out[i].Allowed++
		} else {
			out[i].Rejected++
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TenantID != out[j].TenantID {
			return out[i].TenantID < out[j].TenantID
		}
		return out[i].PolicyKey < out[j].PolicyKey
	})
	return out
}

// NullCount 返回某列取值为空串（即审计表 NULL）的行数。
func NullCount(recs []Record, col Column) int {
	n := 0
	for _, r := range recs {
		if r.Value(col) == "" {
			n++
		}
	}
	return n
}

// IdentityResolver 按审计行上的旁路标识（实验中是 req_id 关联到
// 调度时的令牌租户；生产中对应边缘访问日志 / 令牌注册表 / 网关身份）
// 解析出四个租户维度列。ok=false 表示该行走旁路也无法归属，保持 NULL。
type IdentityResolver func(r Record) (tenantID, tenantSource, policyKey, billingTenant string, ok bool)

// BackfillTenantColumns 原地补齐 TenantID 为空的行的四个租户维度列
// （TenantAggregationColumns 恰好这四列）。已有租户的行不动。
// 返回实际补齐的行数。补齐后按租户聚合的 GROUP BY 列集与迁移要求
// 补齐的列集由同一个 TenantAggregationColumns 派生，不会漂移。
func BackfillTenantColumns(recs []Record, resolve IdentityResolver) int {
	filled := 0
	for i := range recs {
		if recs[i].TenantID != "" {
			continue
		}
		tid, src, pk, bt, ok := resolve(recs[i])
		if !ok || tid == "" {
			continue
		}
		recs[i].TenantID = tid
		recs[i].TenantSource = src
		recs[i].PolicyKey = pk
		recs[i].BillingTenant = bt
		filled++
	}
	return filled
}
