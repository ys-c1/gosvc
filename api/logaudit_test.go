package api

import (
	"bytes"
	"strings"
	"testing"

	"gosvc/internal/logx"
	"gosvc/internal/mask"
	"gosvc/internal/model"
	"gosvc/internal/mw"
	"gosvc/internal/render"
	"gosvc/internal/router"
)

// 十二个示例字段的造数，其中敏感六个（A 组四个 + B 组两个）。
// 各值互不包含，避免抽样时子串误计。
var fixtureBody = []byte(`{"id_card":"11010119900307777X","phone":"13800138000",` +
	`"name":"张三","bank_card":"6222020200112233445","email":"zhangsan@example.com",` +
	`"address":"北京市海淀区中关村大街1号","order_id":"ord-1001","trace_id":"tr-8f3k2",` +
	`"idem_key":"idem-9f8e7d6","tenant":"acme","client_ver":"1.4.2","referer":"ref-banner-9"}`)

var fixtures = map[string][]string{
	// A 组：带个人属性、无排查价值 → 必须脱敏
	"name":      {"张三"},
	"bank_card": {"6222020200112233445"},
	"email":     {"zhangsan@example.com"},
	"address":   {"北京市海淀区中关村大街1号"},
	// B 组：带个人属性、有排查价值 → 哈希落盘
	"id_card": {"11010119900307777X"},
	"phone":   {"13800138000"},
	// C 组：无个人属性、有排查价值 → 保留
	"order_id": {"ord-1001"},
	"trace_id": {"tr-8f3k2"},
	"idem_key": {"idem-9f8e7d6"},
	"tenant":   {"acme"},
	// D 组：无个人属性、无排查价值 → 保留
	"client_ver": {"1.4.2"},
	"referer":    {"ref-banner-9"},
}

func sensitiveFields() []string {
	return append(append([]string{}, mask.GroupA...), mask.GroupB...)
}

func fixtureReq() *Req {
	return &Req{Method: "POST", Path: "/orders/1001/pay", Token: "t-demo",
		Body: append([]byte(nil), fixtureBody...)}
}

// runChain 手工装链，便于挂不同打点做对照实验。处理器回显请求体，模拟资料页。
func runChain(logMW Middleware, req *Req) *Resp {
	r := router.New()
	r.Add("POST", "/orders/:id/pay", func(c *Ctx) { c.Resp.Body = c.Req.Body })
	h, vars, ok := r.Match(req.Method, req.Path)
	if !ok {
		return &Resp{Code: 404}
	}
	req.Vars = vars
	c := model.NewCtx(req)
	mw.Chain(h,
		mw.Recover(),
		mw.RequestID(),
		logMW,
		mw.TenantAuth(map[string]string{"t-demo": "acme"}),
	)(c)
	return c.Resp
}

// 证明一：展示层脱敏对落盘无效——写日志与渲染是两条路径。
func TestLogAuditDisplayMaskLeavesPlaintext(t *testing.T) {
	var sink bytes.Buffer
	lg := logx.New(&sink)

	// 现状：打点整包打印请求体（RawMiddleware），脱敏只挂在展示层。
	resp := runChain(lg.RawMiddleware(), fixtureReq())
	view := render.View(resp.Body)

	// 展示路径：六个敏感字段全部打星，看不到明文。
	for _, f := range sensitiveFields() {
		for _, v := range fixtures[f] {
			if strings.Contains(string(view), v) {
				t.Fatalf("展示层不应出现 %s 明文 %q", f, v)
			}
		}
	}
	// 落盘路径：同一份数据，日志里仍是原值——展示层脱敏管不到这里。
	for _, f := range sensitiveFields() {
		for _, v := range fixtures[f] {
			if !strings.Contains(sink.String(), v) {
				t.Fatalf("落盘日志应含 %s 原值 %q（现状缺陷复现）", f, v)
			}
		}
	}
}

// 证明二：入口统一脱敏最省事，但误伤排查需要的字段。
func TestLogAuditUniformMaskOverMasks(t *testing.T) {
	var sink bytes.Buffer
	lg := logx.New(&sink)

	// 对照实验：十二个字段一律打星。一个点全盖住，不用维护字段集合，最省事。
	runChain(lg.Middleware(mask.ApplyUniform), fixtureReq())
	counts, findings := mask.Sample(sink.Bytes(), fixtures)

	// 省事的一面：敏感字段清零。
	if len(findings) != 0 {
		t.Fatalf("统一脱敏不应有残留：%v", findings)
	}
	// 误伤的一面：C 组排查字段也全灭，按订单号一条日志都检索不到。
	if counts["C"] != 0 {
		t.Fatalf("统一脱敏会误伤 C 组排查字段，期望明文 0 条，实为 %d", counts["C"])
	}
	if strings.Contains(sink.String(), "ord-1001") {
		t.Fatal("统一脱敏后不应再能按订单号检索日志")
	}
}

// 整改：落盘前按字段集合脱敏，抽样验证四组明文条数。
func TestLogAuditPolicyMaskPassesSample(t *testing.T) {
	var sink bytes.Buffer
	opt := DefaultOptions()
	opt.LogSink = &sink
	a, err := New(opt)
	if err != nil {
		t.Fatal(err)
	}
	a.Router.Add("POST", "/orders/:id/pay", func(c *Ctx) { c.Resp.Body = c.Req.Body })

	const n = 5
	for i := 0; i < n; i++ {
		if r := a.Serve(fixtureReq()); r.Code != 200 {
			t.Fatalf("应为 200，实为 %d", r.Code)
		}
	}

	counts, findings := mask.Sample(sink.Bytes(), fixtures)
	for _, f := range findings {
		t.Errorf("残留明文：%s", f)
	}
	if len(findings) != 0 {
		t.FailNow()
	}
	// A、B 两组明文为 0；C 组每行 4 个字段、D 组每行 2 个字段，原样保留。
	if counts["A"] != 0 || counts["B"] != 0 {
		t.Fatalf("A、B 组明文应为 0，实为 A=%d B=%d", counts["A"], counts["B"])
	}
	if counts["C"] != n*4 || counts["D"] != n*2 {
		t.Fatalf("排查字段应原样保留：C 期望 %d 实 %d，D 期望 %d 实 %d",
			n*4, counts["C"], n*2, counts["D"])
	}
	// B 组哈希落盘仍可检索：按手机号摘要能查到 n 行。
	if got := strings.Count(sink.String(), mask.Hash("13800138000")); got != n {
		t.Fatalf("手机号哈希应出现 %d 次，实为 %d", n, got)
	}
	// 业务处理仍拿原值：只有落盘被脱敏。
	if !strings.Contains(string(a.Serve(fixtureReq()).Body), "13800138000") {
		t.Fatal("处理器应仍能看到原始请求体")
	}
}

// 抽样器能抓住漏网打点：模拟一条未整改的错误路径日志，报告字段、位置与条数偏差。
func TestLogAuditSampleReportsResidual(t *testing.T) {
	var sink bytes.Buffer
	lg := logx.New(&sink)

	// 已整改的打点。
	runChain(lg.Middleware(mask.Apply), fixtureReq())
	// 漏网：另一处打点（如错误路径）仍整包打印。
	runChain(lg.RawMiddleware(), fixtureReq())

	_, findings := mask.Sample(sink.Bytes(), fixtures)
	if len(findings) != 6 {
		t.Fatalf("六个敏感字段都应被报出，实为 %d 个：%v", len(findings), findings)
	}
	for _, f := range findings {
		if f.Count != 1 || len(f.Lines) != 1 || f.Lines[0] != 2 {
			t.Errorf("位置或条数不对：%s", f)
		}
		t.Logf("残留明文：%s", f)
	}
}
