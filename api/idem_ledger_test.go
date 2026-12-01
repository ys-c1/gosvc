package api

import (
	"fmt"
	"testing"
)

// 对账用例：同一幂等键、不同请求，逐条记录第二次是否被吞。
//
// 样本请求体含六个示例字段：
//
//	amount, currency, quantity, channel —— 影响结果
//	memo, trace_id                      —— 不影响结果
//
// 四组改参场景分别改请求体、路径参数、租户、方法。
// 不设字段白名单：任何不同的请求体都必须视为不同请求。

const ledgerKey = "K-same"

type ledgerCase struct {
	scenario string
	field    string // 该场景依赖的键字段（修复后应具备）
	mutate   func(*Req)
}

func sampleReq() *Req {
	return &Req{
		Method: "POST",
		Path:   "/orders/42/pay",
		Token:  "t-acme",
		Body:   orderBody("100", "CNY", 1, "alipay", "m0", "t0"),
	}
}

func orderBody(amount, currency string, quantity int, channel, memo, trace string) []byte {
	return []byte(fmt.Sprintf(
		`{"amount":%s,"currency":%q,"quantity":%d,"channel":%q,"memo":%q,"trace_id":%q}`,
		amount, currency, quantity, channel, memo, trace,
	))
}

func ledgerOptions() Options {
	o := DefaultOptions()
	o.RatePerSec = 10000
	o.Tokens = map[string]string{
		"t-acme":     "acme",
		"t-globex":   "globex",
		"t-initech":  "initech",
		"t-umbrella": "umbrella",
		"t-hooli":    "hooli",
		"t-stark":    "stark",
		"t-wayne":    "wayne",
	}
	return o
}

var ledgerMethods = []string{"POST", "PUT", "PATCH", "DELETE", "GET", "HEAD", "OPTIONS"}

func ledgerCases() []ledgerCase {
	cases := []ledgerCase{
		{"S1 改请求体", "body_sha256", func(r *Req) { r.Body = orderBody("200", "CNY", 1, "alipay", "m0", "t0") }},
		{"S1 改请求体", "body_sha256", func(r *Req) { r.Body = orderBody("100", "USD", 1, "alipay", "m0", "t0") }},
		{"S1 改请求体", "body_sha256", func(r *Req) { r.Body = orderBody("100", "CNY", 2, "alipay", "m0", "t0") }},
		{"S1 改请求体", "body_sha256", func(r *Req) { r.Body = orderBody("100", "CNY", 1, "wechat", "m0", "t0") }},
		{"S1 改请求体", "body_sha256", func(r *Req) { r.Body = orderBody("100", "CNY", 1, "alipay", "m1", "t0") }},
		{"S1 改请求体", "body_sha256", func(r *Req) { r.Body = orderBody("100", "CNY", 1, "alipay", "m0", "t1") }},
	}
	for _, id := range []string{"43", "44", "45", "46", "47", "48"} {
		id := id
		cases = append(cases, ledgerCase{"S2 改路径参数", "path", func(r *Req) { r.Path = "/orders/" + id + "/pay" }})
	}
	for _, tok := range []string{"t-globex", "t-initech", "t-umbrella", "t-hooli", "t-stark", "t-wayne"} {
		tok := tok
		cases = append(cases, ledgerCase{"S3 改租户", "tenant", func(r *Req) { r.Token = tok }})
	}
	for _, m := range []string{"PUT", "PATCH", "DELETE", "GET", "HEAD", "OPTIONS"} {
		m := m
		cases = append(cases, ledgerCase{"S4 改方法", "method", func(r *Req) { r.Method = m }})
	}
	return cases
}

// TestIdemLedger 逐条对账：第二次请求是否执行、是否命中缓存。
func TestIdemLedger(t *testing.T) {
	type tally struct {
		cases, leaks, secondExecs int
		deviations                []int
	}
	sum := map[string]*tally{}

	for _, c := range ledgerCases() {
		a, err := New(ledgerOptions())
		if err != nil {
			t.Fatal(err)
		}
		execs := 0
		h := func(ctx *Ctx) {
			execs++
			ctx.Resp.Body = []byte(ctx.Req.Method + " " + ctx.Req.Path + " " + ctx.Req.Tenant)
		}
		for _, m := range ledgerMethods {
			a.Router.Add(m, "/orders/:id/pay", h)
		}

		first := sampleReq()
		second := sampleReq()
		c.mutate(second)

		_, hit1 := a.ServeIdempotent(ledgerKey, first)
		_, hit2 := a.ServeIdempotent(ledgerKey, second)
		secondExecuted := execs == 2
		leaked := hit2 // 第二次被当成重复，复用首次响应
		deviation := execs - 2

		if hit1 {
			t.Fatalf("%s: 首次请求不应命中缓存", c.scenario)
		}
		if sum[c.scenario] == nil {
			sum[c.scenario] = &tally{}
		}
		s := sum[c.scenario]
		s.cases++
		if leaked {
			s.leaks++
		}
		if secondExecuted {
			s.secondExecs++
		}
		s.deviations = append(s.deviations, deviation)

		t.Logf("对账 | %s | 缺失字段=%-11s | 首次执行=1 第二次执行=%v 命中缓存=%v 实际执行=%d 应执行=2 偏差=%+d | 漏挡=%v",
			c.scenario, c.field, secondExecuted, hit2, execs, deviation, leaked)
	}

	fieldOf := map[string]string{
		"S1 改请求体":  "body_sha256",
		"S2 改路径参数": "path",
		"S3 改租户":   "tenant",
		"S4 改方法":   "method",
	}
	for _, sc := range []string{"S1 改请求体", "S2 改路径参数", "S3 改租户", "S4 改方法"} {
		s := sum[sc]
		t.Logf("汇总 | %s | 用例=%d 漏挡=%d 第二次执行=%d 偏差合计=%+d",
			sc, s.cases, s.leaks, s.secondExecs, total(s.deviations))
		if s.leaks > 1 {
			t.Logf("超限 | 场景=%s | 缺失字段=%s | 漏挡=%d 次（应为 0），次数偏差=%+d",
				sc, fieldOf[sc], s.leaks, total(s.deviations))
		}
	}
}

func total(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	return n
}

// TestIdemCompositeKey 修复后的硬断言：四组场景一次都不能漏挡。
func TestIdemCompositeKey(t *testing.T) {
	for _, c := range ledgerCases() {
		a, err := New(ledgerOptions())
		if err != nil {
			t.Fatal(err)
		}
		execs := 0
		h := func(ctx *Ctx) { execs++; ctx.Resp.Body = []byte(ctx.Req.Method) }
		for _, m := range ledgerMethods {
			a.Router.Add(m, "/orders/:id/pay", h)
		}
		first := sampleReq()
		second := sampleReq()
		c.mutate(second)

		a.ServeIdempotent(ledgerKey, first)
		_, hit := a.ServeIdempotent(ledgerKey, second)
		if hit {
			t.Errorf("%s（%s）: 不同请求被当成重复，第二次未执行", c.scenario, c.field)
		}
		if execs != 2 {
			t.Errorf("%s（%s）: 应执行 2 次，实为 %d", c.scenario, c.field, execs)
		}
	}
}
