package mw

import (
	"fmt"
	"testing"

	"gosvc/internal/model"
)

// okHandler 永远放行并记录最终到达的租户。
func okHandler(got *string) model.Handler {
	return func(c *model.Ctx) {
		*got = c.Req.Tenant
	}
}

func serve(mw model.Middleware, req *model.Req) *model.Resp {
	c := model.NewCtx(req)
	got := ""
	mw(okHandler(&got))(c)
	return c.Resp
}

// 证明 1：鉴权失败时 Req.Tenant 保持零值（空串），且请求被 401 拒绝。
func TestProof_AuthFailureLeavesEmptyTenant(t *testing.T) {
	tokens := map[string]string{"t-a": "acme", "t-b": "globex"}
	auth := TenantAuth(tokens)

	for _, bad := range []string{"", "nope", "forged", "T-A"} {
		req := &model.Req{Method: "POST", Path: "/orders/1/pay", Token: bad}
		c := model.NewCtx(req)
		reached := false
		auth(func(c *model.Ctx) { reached = true })(c)

		if c.Resp.Code != 401 {
			t.Fatalf("token=%q 应 401，实为 %d", bad, c.Resp.Code)
		}
		if req.Tenant != "" {
			t.Fatalf("token=%q 鉴权失败后租户应为空串，实为 %q", bad, req.Tenant)
		}
		if reached {
			t.Fatalf("token=%q 鉴权失败不应到达下游", bad)
		}
	}
}

// 证明 2：限流键直接取 Req.Tenant；鉴权失败的请求租户为空串，
// 因此在“限流在鉴权之前（或绕过鉴权直连限流）”的顺序下，全部落入同一个 "" 桶。
func TestProof_UnauthenticatedShareOneEmptyBucket(t *testing.T) {
	l := NewLimiter(10)
	rl := l.Middleware()

	// 模拟漏洞装配：限流在鉴权外（先），未鉴权请求 Tenant 仍是零值。
	for i := 0; i < 200; i++ {
		req := &model.Req{Method: "POST", Path: "/orders/1/pay", Token: fmt.Sprintf("forged-%d", i)}
		serve(rl, req)
	}

	keys := l.Buckets()
	if len(keys) != 1 || keys[0] != "" {
		t.Fatalf("200 条不同 token 的未鉴权请求应只建 1 个空串桶，实为 %q", keys)
	}
	t.Logf("桶表=%q（200 条伪造请求共用 1 个桶）", keys)
}

// 证明 3：已鉴权的不同租户各有独立桶；空串桶与租户桶互不影响（各计各的）。
func TestProof_AuthenticatedTenantsGetSeparateBuckets(t *testing.T) {
	l := NewLimiter(10)
	rl := l.Middleware()

	for _, tenant := range []string{"acme", "globex", "initech"} {
		req := &model.Req{Tenant: tenant, Token: "t-" + tenant}
		if serve(rl, req).Code != 200 {
			t.Fatalf("租户 %s 首请求应放行", tenant)
		}
	}
	// 再来一条未鉴权请求，落进空串桶。
	if serve(rl, &model.Req{Token: "forged"}).Code != 200 {
		t.Fatal("空串桶首请求应放行")
	}

	keys := l.Buckets()
	want := []string{"", "acme", "globex", "initech"}
	if len(keys) != len(want) {
		t.Fatalf("应建 %d 个桶，实为 %v", len(want), keys)
	}
	for i, k := range want {
		if keys[i] != k {
			t.Fatalf("桶键不匹配：want %v got %v", want, keys)
		}
	}
	t.Logf("桶表=%q（三个租户桶 + 一个未鉴权空串桶）", keys)
}

// 证明 4（共享通行证）：攻击者打空 "" 桶后，任何走同一桶的请求都被 429，
// 包括与攻击完全无关、本应通过鉴权的正常租户——只要它的请求也带着空租户进入限流。
func TestProof_SharedBucketDeniesNormalTenants(t *testing.T) {
	l := NewLimiter(10)
	rl := l.Middleware()

	// 攻击者用 200 条伪造请求猛打共享的 "" 桶。
	denied := 0
	for i := 0; i < 200; i++ {
		if serve(rl, &model.Req{Token: fmt.Sprintf("atk-%d", i)}).Code == 429 {
			denied++
		}
	}
	if denied == 0 {
		t.Fatal("攻击流量本身应大量触发 429")
	}

	// 受害者是合法租户，但按漏洞顺序它进入限流时 Tenant 还没被鉴权中间件填上，
	// 即同样以空串键取桶——拿到的正是被打空的那个。
	victim := serve(rl, &model.Req{Token: "t-acme" /* Tenant 未填，仍为 "" */})
	if victim.Code != 429 {
		t.Fatalf("共享桶被打空后正常租户应被 429 连带拒绝，实为 %d", victim.Code)
	}
	if !l.HasBucket("acme") {
		t.Log("受害者从未拥有自己的桶：它自始至终只用过攻击者的空串桶")
	}
}

// 证明 5（修复后对照）：鉴权在前时，未鉴权请求在限流之前就被 401，
// 桶表里根本不会出现空串桶；攻击者打不到任何限流桶，正常租户零影响。
func TestProof_AuthFirstKeepsLimiterClean(t *testing.T) {
	tokens := map[string]string{"t-acme": "acme", "t-globex": "globex"}
	l := NewLimiter(10)
	// Chain 按声明顺序由外到内包装：TenantAuth 在外（先执行），限流在内。
	chain := Chain(okHandler(new(string)), TenantAuth(tokens), l.Middleware())

	for i := 0; i < 200; i++ {
		c := model.NewCtx(&model.Req{Token: fmt.Sprintf("forged-%d", i)})
		chain(c)
		if c.Resp.Code != 401 {
			t.Fatalf("第 %d 条伪造请求应 401，实为 %d", i, c.Resp.Code)
		}
	}
	if keys := l.Buckets(); len(keys) != 0 {
		t.Fatalf("鉴权在前时限流器不应为伪造请求建任何桶，实为 %v", keys)
	}

	// 合法租户照常建自己的桶并放行。
	for i := 0; i < 10; i++ {
		c := model.NewCtx(&model.Req{Token: "t-acme"})
		chain(c)
		if c.Resp.Code != 200 {
			t.Fatalf("合法租户第 %d 条请求应 200，实为 %d", i, c.Resp.Code)
		}
	}
	if keys := l.Buckets(); len(keys) != 1 || keys[0] != "acme" {
		t.Fatalf("应只有 acme 一个租户桶，实为 %v", keys)
	}
}
