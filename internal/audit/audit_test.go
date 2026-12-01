package audit

import (
	"testing"
	"time"

	"gosvc/internal/model"
	"gosvc/internal/mw"
)

// TestColumnSet_BackfillEqualsAggregation 锁定任务的关键断言：
// 迁移后必须补齐的列集，恰好等于审计表按租户聚合时 GROUP BY 读取的全部维度列。
func TestColumnSet_BackfillEqualsAggregation(t *testing.T) {
	want := []Column{ColTenantID, ColTenantSource, ColPolicyKey, ColBillingTenant}
	if !SameColumnSet(BackfillColumns(), want) {
		t.Fatalf("BackfillColumns=%v want %v", BackfillColumns(), want)
	}
	if !SameColumnSet(AggregateColumns(), want) {
		t.Fatalf("AggregateColumns=%v want %v", AggregateColumns(), want)
	}
	if !SameColumnSet(BackfillColumns(), AggregateColumns()) {
		t.Fatalf("补齐列集 %v 与聚合列集 %v 不一致", BackfillColumns(), AggregateColumns())
	}
	got := GroupByColumns(TenantRollupSQL())
	if !SameColumnSet(got, want) {
		t.Fatalf("TenantRollupSQL GROUP BY=%v want %v", got, want)
	}
}

func TestNullRate(t *testing.T) {
	recs := []Record{
		{Seq: 1, TenantID: "acme"},
		{Seq: 2, TenantID: ""},
		{Seq: 3, TenantID: "globex"},
		{Seq: 4, TenantID: ""},
	}
	if got := NullRate(recs, ColTenantID); got != 0.5 {
		t.Fatalf("tenant_id null rate = %v, want 0.5", got)
	}
	if got := NullCount(recs, ColTenantID); got != 2 {
		t.Fatalf("NullCount = %d, want 2", got)
	}
	if v := (Record{Status: 200}).Value(ColStatus); v != "200" {
		t.Fatalf("Status Value = %q", v)
	}
	if v := (Record{}).Value(ColTenantID); v != "" {
		t.Fatalf("空租户 Value 应返回空串表示 NULL，得 %q", v)
	}
}

func TestRollupByTenantUnknownBucket(t *testing.T) {
	recs := []Record{
		{TenantID: "acme", TenantSource: "token", PolicyKey: "acme", BillingTenant: "acme", Status: 200},
		{TenantID: "acme", TenantSource: "token", PolicyKey: "acme", BillingTenant: "acme", Status: 429},
		{TenantID: "", TenantSource: "", PolicyKey: "", BillingTenant: "", Status: 429},
		{TenantID: "", TenantSource: "", PolicyKey: "", BillingTenant: "", Status: 429},
	}
	rolls := RollupByTenant(recs)
	if len(rolls) != 2 {
		t.Fatalf("聚合组数 = %d, want 2（acme + 空租户未归属桶）: %+v", len(rolls), rolls)
	}
	var unknown *TenantRollup
	for i := range rolls {
		if rolls[i].TenantID == "" {
			unknown = &rolls[i]
		}
	}
	if unknown == nil || unknown.Requests != 2 || unknown.Rejected != 2 {
		t.Fatalf("未归属桶应为 2 条全拒绝，得 %+v", unknown)
	}
}

func TestBackfillTenantColumns(t *testing.T) {
	recs := []Record{
		{ReqID: "1", TenantID: "acme", TenantSource: "token", PolicyKey: "acme", BillingTenant: "acme"},
		{ReqID: "2", TenantID: ""},
		{ReqID: "3", TenantID: ""},
	}
	id := map[string]string{"2": "globex", "3": "initech"}
	filled := BackfillTenantColumns(recs, func(r Record) (string, string, string, string, bool) {
		t, ok := id[r.ReqID]
		if !ok {
			return "", "", "", "", false
		}
		return t, "backfill:reqid_join", t, t, true
	})
	if filled != 2 {
		t.Fatalf("补齐行数 = %d, want 2", filled)
	}
	if recs[1].TenantID != "globex" || recs[1].TenantSource != "backfill:reqid_join" ||
		recs[1].PolicyKey != "globex" || recs[1].BillingTenant != "globex" {
		t.Fatalf("第 2 行四列未正确补齐: %+v", recs[1])
	}
	if recs[0].TenantID != "acme" {
		t.Fatalf("已有租户的行不应被改写: %+v", recs[0])
	}
	if n := NullCount(recs, ColTenantID); n != 0 {
		t.Fatalf("回填后仍有 %d 个空租户", n)
	}
}

// runChainWithAudit 用固定时钟驱动真实的四种中间件链 + 外层审计，返回审计行。
func runChainWithAudit(t *testing.T, authFirst bool, limitPerSec int, tokens map[string]string, reqs []*model.Req) []Record {
	t.Helper()
	clock := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	rec := NewRecorder(now)
	h := func(c *model.Ctx) { c.Resp.Body = []byte("ok") }
	parts := []model.Middleware{mw.Recover(), mw.RequestID(), rec.Middleware()}
	if authFirst {
		parts = append(parts, mw.TenantAuth(tokens), mw.RateLimitWithClock(limitPerSec, now))
	} else {
		parts = append(parts, mw.RateLimitWithClock(limitPerSec, now), mw.TenantAuth(tokens))
	}
	chain := mw.Chain(h, parts...)
	for _, req := range reqs {
		chain(model.NewCtx(req))
	}
	return rec.Records()
}

// TestOrderFlipsRateLimitedCohortAuthState 证明顺序一换，被限流队列的
// 鉴权状态与审计租户列同时翻转：限流在前时 429 行未鉴权且四列 NULL；
// 鉴权在前时 429 行已鉴权且租户四列齐全。
func TestOrderFlipsRateLimitedCohortAuthState(t *testing.T) {
	tokens := map[string]string{"tok-acme": "acme"}
	reqs := []*model.Req{
		{Method: "POST", Path: "/work", Token: "tok-acme"}, // 桶初始 1 令牌：放行
		{Method: "POST", Path: "/work", Token: "tok-acme"}, // 时钟不推进、无补充：429
	}

	t.Run("limit-first: 429 发生在鉴权之前 -> 租户列全空", func(t *testing.T) {
		recs := runChainWithAudit(t, false, 1, tokens, reqs)
		if len(recs) != 2 {
			t.Fatalf("外层审计应落 2 行，得 %d", len(recs))
		}
		var denied *Record
		for i := range recs {
			if recs[i].Status == 429 {
				denied = &recs[i]
			}
		}
		if denied == nil {
			t.Fatal("应有一条 429 审计行")
		}
		if denied.AuthState != "not_reached" || denied.Decision != "rate_limited" || denied.DecisionStage != "rate_limit" {
			t.Fatalf("429 行决策标记错误: %+v", denied)
		}
		if denied.TenantID != "" || denied.TenantSource != "" || denied.PolicyKey != "" || denied.BillingTenant != "" {
			t.Fatalf("限流在前时 429 行四个租户列应为 NULL，得 %+v", denied)
		}
	})

	t.Run("auth-first: 429 发生在鉴权之后 -> 租户列齐全", func(t *testing.T) {
		recs := runChainWithAudit(t, true, 1, tokens, reqs)
		if len(recs) != 2 {
			t.Fatalf("外层审计应落 2 行，得 %d", len(recs))
		}
		var denied *Record
		for i := range recs {
			if recs[i].Status == 429 {
				denied = &recs[i]
			}
		}
		if denied == nil {
			t.Fatal("应有一条 429 审计行")
		}
		if denied.AuthState != "authenticated" || denied.Decision != "rate_limited" || denied.DecisionStage != "rate_limit" {
			t.Fatalf("429 行决策标记错误: %+v", denied)
		}
		if denied.TenantID != "acme" || denied.TenantSource != "token" ||
			denied.PolicyKey != "acme" || denied.BillingTenant != "acme" {
			t.Fatalf("鉴权在前时 429 行四个租户列应齐全，得 %+v", denied)
		}
	})
}
