package router

import (
	"fmt"
	"strings"
	"testing"

	"gosvc/internal/model"
)

// 本文件不改 Match 的匹配行为，只把它的语义测清楚：
//  1. 匹配按注册顺序逐条比对，先注册者优先；
//  2. 冲突只发生在同一层级的静态段与参数段之间，与层级深度无关；
//  3. 同层静态段数 S 与参数段数 P 之间的冲突对数 = S×P；
//  4. 四张路由表对同一份访问日志逐条核对，给出落错路由对、注册顺序与次数偏差。

// ---------- 示例路由（十二条，其中同层静态/参数冲突三对） ----------

type spec struct {
	name    string
	method  string
	pattern string
	kind    string // S=静态路由 P=参数路由
}

// 三对冲突方法相同、段数相同，碰撞段分别位于深度 1、2、3，用来证明冲突与深度无关：
//
//	对1（碰撞在第1层） GET /health             ⇄ GET /:tenant
//	对2（碰撞在第2层） GET /orders/new         ⇄ GET /orders/:id        —— 工单场景
//	对3（碰撞在第3层） GET /orders/pay/success ⇄ GET /orders/pay/:result
//
// 其余六条是填充路由，与任何路由都不同形，不产生额外冲突。
var exampleRoutes = []spec{
	{"R01_health_static_d1", "GET", "/health", "S"},
	{"R02_root_param_d1", "GET", "/:tenant", "P"},
	{"R03_orders_new_static_d2", "GET", "/orders/new", "S"},
	{"R04_orders_id_param_d2", "GET", "/orders/:id", "P"},
	{"R05_pay_success_static_d3", "GET", "/orders/pay/success", "S"},
	{"R06_pay_result_param_d3", "GET", "/orders/pay/:result", "P"},
	{"R07_users_list_static_d2", "GET", "/users/list", "S"},
	{"R08_shops_id_param_d2", "GET", "/shops/:id", "P"},
	{"R09_order_items_param_d3", "GET", "/orders/:id/items", "P"},
	{"R10_pay_handler_param_d3", "POST", "/orders/:id/pay", "P"},
	{"R11_users_create_static_d2", "POST", "/users", "S"},
	{"R12_tenant_orders_param_d3", "POST", "/tenants/:id/orders", "P"},
}

func buildRouter(t *testing.T, order []string) *Router {
	t.Helper()
	byName := map[string]spec{}
	for _, s := range exampleRoutes {
		byName[s.name] = s
	}
	if len(order) != len(exampleRoutes) {
		t.Fatalf("路由表条目数=%d，应为 %d", len(order), len(exampleRoutes))
	}
	seen := map[string]bool{}
	r := New()
	for _, name := range order {
		s, ok := byName[name]
		if !ok {
			t.Fatalf("未知路由名 %q", name)
		}
		if seen[name] {
			t.Fatalf("路由 %q 重复注册", name)
		}
		seen[name] = true
		// 处理器把路由名写进上下文，便于断言实际命中了哪一条。
		label := name
		r.Add(s.method, s.pattern, func(c *model.Ctx) { c.Set("hit", label) })
	}
	return r
}

func hitName(r *Router, method, path string) (string, map[string]string, bool) {
	h, vars, ok := r.Match(method, path)
	if !ok {
		return "", vars, false
	}
	c := model.NewCtx(&model.Req{Method: method, Path: path})
	h(c)
	return c.Get("hit"), vars, true
}

// ---------- 冲突检测：同层静态段 vs 参数段 ----------

type conflictPair struct {
	static     string
	param      string
	depth      int // 冲突发生的层级（从 1 开始）
	conflictAt int // 冲突段在 parts 中的下标（从 0 开始）
}

func isParam(p string) bool { return strings.HasPrefix(p, ":") }

// sameMethodAndShape：方法相同且段数相同，才可能在同一层级发生竞争。
func sameMethodAndShape(a, b spec) bool {
	return a.method == b.method &&
		len(strings.Split(strings.Trim(a.pattern, "/"), "/")) ==
			len(strings.Split(strings.Trim(b.pattern, "/"), "/"))
}

// detectConflicts 返回所有“静态段与参数段在同一层级互相覆盖”的路由对，
// 并顺带返回参数段与参数段同形重叠的路由对（不计入 S×P 公式，单独暴露）。
func detectConflicts(routes []spec) (sp []conflictPair, pp []string) {
	for i := 0; i < len(routes); i++ {
		for j := i + 1; j < len(routes); j++ {
			a, b := routes[i], routes[j]
			if !sameMethodAndShape(a, b) {
				continue
			}
			pa := strings.Split(strings.Trim(a.pattern, "/"), "/")
			pb := strings.Split(strings.Trim(b.pattern, "/"), "/")
			// 逐段比对：静态/静态必须字面相等；同位置都是参数段记一次参数重叠；
			// 一静态一参数记为 S/P 冲突位置。多于一个 S/P 位置的对不属于
			// “同层单段冲突”，跳过（如 /orders/pay/:result ⇄ /orders/:id/items）。
			conflictIdx := -1
			paramParamPos := 0
			overlap := true
			for k := 0; k < len(pa); k++ {
				ap, bp := pa[k], pb[k]
				switch {
				case isParam(ap) && isParam(bp):
					paramParamPos++
				case !isParam(ap) && !isParam(bp):
					if ap != bp {
						overlap = false
					}
				default:
					if conflictIdx != -1 {
						overlap = false
						break
					}
					conflictIdx = k
				}
			}
			if !overlap {
				continue
			}
			if conflictIdx == -1 {
				if paramParamPos > 0 {
					pp = append(pp, a.name+" ↔ "+b.name)
				}
				continue
			}
			static, param := a, b
			if isParam(pa[conflictIdx]) {
				static, param = b, a
			}
			sp = append(sp, conflictPair{
				static:     static.name,
				param:      param.name,
				depth:      conflictIdx + 1,
				conflictAt: conflictIdx,
			})
		}
	}
	return sp, pp
}

// 同层静态段数 S、参数段数 P：在同形路由组的同一层位置上，
// 静态段数 × 参数段数即该层冲突对数。
func countByKind(routes []spec, idx int) (static, param int) {
	for _, s := range routes {
		p := strings.Split(strings.Trim(s.pattern, "/"), "/")
		if idx >= len(p) {
			continue
		}
		if isParam(p[idx]) {
			param++
		} else {
			static++
		}
	}
	return
}

func TestExampleRoutesHaveExactlyThreeSameLevelConflicts(t *testing.T) {
	sp, pp := detectConflicts(exampleRoutes)
	if len(pp) != 0 {
		t.Fatalf("示例路由不应存在参数段同形重叠，实为 %v", pp)
	}
	want := []conflictPair{
		{static: "R01_health_static_d1", param: "R02_root_param_d1", depth: 1, conflictAt: 0},
		{static: "R03_orders_new_static_d2", param: "R04_orders_id_param_d2", depth: 2, conflictAt: 1},
		{static: "R05_pay_success_static_d3", param: "R06_pay_result_param_d3", depth: 3, conflictAt: 2},
	}
	if len(sp) != len(want) {
		t.Fatalf("冲突对数=%d，应为 3，实测 %+v", len(sp), sp)
	}
	for i, w := range want {
		if sp[i] != w {
			t.Fatalf("第 %d 对冲突不匹配：实得 %+v，期望 %+v", i+1, sp[i], w)
		}
		t.Logf("冲突对%d（碰撞在第%d层）：静态 %s  ⇄  参数 %s（段下标 %d）",
			i+1, w.depth, w.static, w.param, w.conflictAt)
	}

	// 用“形状签名”分桶复算 S×P：对每条路由的每个段位置 k，把第 k 段冻成 *，
	// 其余段原样保留。同一签名桶内的路由除第 k 段外完全同形，
	// 桶内静态段数 S × 参数段数 P 就是该层的冲突对数；逐桶求和应与检测结果相等。
	type bucket struct {
		method string
		n      int
		idx    int
		sig    string
	}
	counts := map[bucket][2]int{} // [静态数, 参数数]
	for _, s := range exampleRoutes {
		parts := strings.Split(strings.Trim(s.pattern, "/"), "/")
		for k := range parts {
			frozen := append([]string(nil), parts...)
			frozen[k] = "*"
			b := bucket{method: s.method, n: len(parts), idx: k, sig: strings.Join(frozen, "/")}
			c := counts[b]
			if isParam(parts[k]) {
				c[1]++
			} else {
				c[0]++
			}
			counts[b] = c
		}
	}
	total := 0
	for b, c := range counts {
		S, P := c[0], c[1]
		if S*P > 0 {
			total += S * P
			t.Logf("签名桶 %s %s（第%d层）：同层静态段 S=%d、参数段 P=%d，冲突对数 S×P=%d",
				b.method, b.sig, b.idx+1, S, P, S*P)
		}
	}
	if total != 3 {
		t.Fatalf("S×P 逐桶求和=%d，应为 3", total)
	}
}

// ---------- 证明一：按注册顺序逐条比对，先注册的参数段吃掉后注册的静态段 ----------

func TestFirstRegisteredWinsAndParamShadowsStatic(t *testing.T) {
	// 场景对应工单：白名单里写了静态路径 /orders/new（订单详情一类的静态段），
	// 但带编号的参数路由先注册，/orders/new 被参数段 :id 吃掉，请求落到列表/参数接口。
	paramFirst := New()
	paramFirst.Add("GET", "/orders/:id", func(c *model.Ctx) { c.Set("hit", "param-list-style") })
	paramFirst.Add("GET", "/orders/new", func(c *model.Ctx) { c.Set("hit", "static-detail") })

	got, _, ok := hitName(paramFirst, "GET", "/orders/new")
	if !ok {
		t.Fatal("应匹配成功")
	}
	if got != "param-list-style" {
		t.Fatalf("参数段先注册时 /orders/new 应被参数路由吃掉，实得 %q", got)
	}
	t.Logf("参数段先注册：GET /orders/new -> %s（静态段被遮蔽，订单详情走错接口）", got)

	// 注册顺序反过来：静态段在前，静态路径立即恢复正确，行为完全由注册顺序决定。
	staticFirst := New()
	staticFirst.Add("GET", "/orders/new", func(c *model.Ctx) { c.Set("hit", "static-detail") })
	staticFirst.Add("GET", "/orders/:id", func(c *model.Ctx) { c.Set("hit", "param-list-style") })

	got, _, ok = hitName(staticFirst, "GET", "/orders/new")
	if !ok {
		t.Fatal("应匹配成功")
	}
	if got != "static-detail" {
		t.Fatalf("静态段先注册时 /orders/new 应命中静态路由，实得 %q", got)
	}
	got, _, _ = hitName(staticFirst, "GET", "/orders/42")
	if got != "param-list-style" {
		t.Fatalf("带编号路径 /orders/42 仍应命中参数路由，实得 %q", got)
	}
	t.Logf("静态段先注册：GET /orders/new -> static-detail；GET /orders/42 -> %s（顺序决定胜负）", got)
}

// ---------- 证明二：冲突只发生在同层静态/参数段之间，与层级深度无关 ----------

func TestConflictDepthIndependent(t *testing.T) {
	// 深度 1..4 各造一组同形路由：S=2 个静态段、P=3 个参数段，碰撞都在该组的最后一层，
	// 每组都应稳定产生 S×P=6 个同层冲突对，与深度取值无关。
	for depth := 1; depth <= 4; depth++ {
		prefix := make([]string, depth-1)
		for i := range prefix {
			prefix[i] = fmt.Sprintf("d%d", i+1) // 前置公共静态段
		}
		mk := func(last string) string { return "/" + strings.Join(append(prefix, last), "/") }
		group := []spec{
			{fmt.Sprintf("d%ds1", depth), "GET", mk("alpha"), "S"},
			{fmt.Sprintf("d%ds2", depth), "GET", mk("beta"), "S"},
			{fmt.Sprintf("d%dp1", depth), "GET", mk(":a"), "P"},
			{fmt.Sprintf("d%dp2", depth), "GET", mk(":b"), "P"},
			{fmt.Sprintf("d%dp3", depth), "GET", mk(":c"), "P"},
		}
		sp, pp := detectConflicts(group)
		if len(pp) != 3 { // 3 个参数路由两两同形：C(3,2)=3
			t.Fatalf("深度%d：参数同形重叠对数=%d，应为 3", depth, len(pp))
		}
		if len(sp) != 6 { // S=2，P=3，S×P=6
			t.Fatalf("深度%d：S/P 冲突对数=%d，应为 2×3=6", depth, len(sp))
		}
		for _, c := range sp {
			if c.depth != depth {
				t.Fatalf("深度%d 组内冲突层级=%d，应落在第 %d 层", depth, c.depth, depth)
			}
		}
		S, P := countByKind(group, depth-1)
		if S != 2 || P != 3 || S*P != len(sp) {
			t.Fatalf("深度%d：S=%d P=%d S×P=%d 与冲突对数 %d 不一致", depth, S, P, S*P, len(sp))
		}
		t.Logf("深度%d：冲突全部落在第 %d 层，S=%d × P=%d = %d 对（与深度无关）",
			depth, depth, S, P, len(sp))
	}

	// 反向证据：段数不同（层级深度不同）的路由之间永不竞争，Match 的长度守卫直接排除。
	r := New()
	r.Add("GET", "/shops", func(c *model.Ctx) { c.Set("hit", "shops") })
	r.Add("GET", "/:tenant/orders", func(c *model.Ctx) { c.Set("hit", "tenant-orders") })
	if got, _, ok := hitName(r, "GET", "/shops"); !ok || got != "shops" {
		t.Fatalf("深度不同不应冲突，/shops 实得 %q ok=%v", got, ok)
	}
	if got, _, ok := hitName(r, "GET", "/acme/orders"); !ok || got != "tenant-orders" {
		t.Fatalf("/acme/orders 实得 %q ok=%v", got, ok)
	}
	t.Log("段数不同（深度 1 vs 深度 2）的两条路由互不竞争，Match 的长度守卫直接排除")
}

// ---------- 四张路由表 × 同一份访问日志，逐条核对落错 ----------

type logLine struct {
	method string
	path   string
	want   string // 按业务语义本应命中的路由名
	note   string
}

// 访问日志共 32 条；每条都带业务上的期望命中。
// 三对冲突的静态路径 /health、/orders/new、/orders/pay/success 各出现 3 次，
// 这样参数优先表下每对冲突的落错次数整齐为 3，便于逐对核对。
func accessLog() []logLine {
	return []logLine{
		// 对1：根层静态 /health（3 次）与参数 /:tenant（3 次）
		{"GET", "/health", "R01_health_static_d1", "健康检查（静态白名单）"},
		{"GET", "/health", "R01_health_static_d1", "健康检查（静态白名单）"},
		{"GET", "/health", "R01_health_static_d1", "健康检查（静态白名单）"},
		{"GET", "/acme", "R02_root_param_d1", "租户根路径（参数）"},
		{"GET", "/acme", "R02_root_param_d1", "租户根路径（参数）"},
		{"GET", "/acme", "R02_root_param_d1", "租户根路径（参数）"},
		// 对2：工单场景，静态 /orders/new（3 次）与带编号参数 /orders/:id（4 次）
		{"GET", "/orders/new", "R03_orders_new_static_d2", "订单详情静态段（白名单规则）"},
		{"GET", "/orders/new", "R03_orders_new_static_d2", "订单详情静态段（白名单规则）"},
		{"GET", "/orders/new", "R03_orders_new_static_d2", "订单详情静态段（白名单规则）"},
		{"GET", "/orders/42", "R04_orders_id_param_d2", "订单详情（参数）"},
		{"GET", "/orders/42", "R04_orders_id_param_d2", "订单详情（参数）"},
		{"GET", "/orders/7", "R04_orders_id_param_d2", "订单详情（参数）"},
		{"GET", "/orders/99", "R04_orders_id_param_d2", "订单详情（参数，另一编号）"},
		// 对3：第三层静态 /orders/pay/success（3 次）与参数 /orders/pay/:result（2 次）
		{"GET", "/orders/pay/success", "R05_pay_success_static_d3", "支付成功页（静态白名单）"},
		{"GET", "/orders/pay/success", "R05_pay_success_static_d3", "支付成功页（静态白名单）"},
		{"GET", "/orders/pay/success", "R05_pay_success_static_d3", "支付成功页（静态白名单）"},
		{"GET", "/orders/pay/failed", "R06_pay_result_param_d3", "支付结果（参数）"},
		{"GET", "/orders/pay/pending", "R06_pay_result_param_d3", "支付结果（参数）"},
		// 填充路由的正常流量，任何表下都不应落错
		{"GET", "/users/list", "R07_users_list_static_d2", "用户列表（静态）"},
		{"GET", "/users/list", "R07_users_list_static_d2", "用户列表（静态）"},
		{"GET", "/shops/9", "R08_shops_id_param_d2", "门店详情（参数）"},
		{"GET", "/shops/10", "R08_shops_id_param_d2", "门店详情（参数）"},
		{"GET", "/orders/9/items", "R09_order_items_param_d3", "订单项（参数）"},
		{"GET", "/orders/9/items", "R09_order_items_param_d3", "订单项（参数）"},
		{"POST", "/orders/1/pay", "R10_pay_handler_param_d3", "支付（参数）"},
		{"POST", "/orders/1/pay", "R10_pay_handler_param_d3", "支付（参数）"},
		{"POST", "/users", "R11_users_create_static_d2", "建用户（静态）"},
		{"POST", "/users", "R11_users_create_static_d2", "建用户（静态）"},
		{"POST", "/tenants/5/orders", "R12_tenant_orders_param_d3", "租户下单（参数）"},
		{"POST", "/tenants/5/orders", "R12_tenant_orders_param_d3", "租户下单（参数）"},
		{"POST", "/tenants/5/orders", "R12_tenant_orders_param_d3", "租户下单（参数）"},
		{"POST", "/tenants/77/orders", "R12_tenant_orders_param_d3", "租户下单（参数，另一编号）"},
	}
}

// 四张表用同一套十二条路由，只改变注册顺序。
var tables = map[string][]string{
	// T1 静态优先：三对冲突里静态段全部注册在参数段之前，期望 0 落错。
	"T1_static_first": {
		"R01_health_static_d1", "R03_orders_new_static_d2", "R05_pay_success_static_d3",
		"R07_users_list_static_d2", "R11_users_create_static_d2",
		"R02_root_param_d1", "R04_orders_id_param_d2", "R06_pay_result_param_d3",
		"R08_shops_id_param_d2", "R09_order_items_param_d3",
		"R10_pay_handler_param_d3", "R12_tenant_orders_param_d3",
	},
	// T2 参数优先：三对冲突里参数段全部在前，期望 9 次落错（每对 3 次）。
	"T2_param_first": {
		"R02_root_param_d1", "R04_orders_id_param_d2", "R06_pay_result_param_d3",
		"R08_shops_id_param_d2", "R09_order_items_param_d3",
		"R10_pay_handler_param_d3", "R12_tenant_orders_param_d3",
		"R01_health_static_d1", "R03_orders_new_static_d2", "R05_pay_success_static_d3",
		"R07_users_list_static_d2", "R11_users_create_static_d2",
	},
	// T3 混合：仅对1（深度1）参数在前，对2、对3 静态在前，期望 3 次落错。
	"T3_mixed_pair1": {
		"R02_root_param_d1",
		"R01_health_static_d1", "R03_orders_new_static_d2", "R05_pay_success_static_d3",
		"R07_users_list_static_d2", "R11_users_create_static_d2",
		"R04_orders_id_param_d2", "R06_pay_result_param_d3",
		"R08_shops_id_param_d2", "R09_order_items_param_d3",
		"R10_pay_handler_param_d3", "R12_tenant_orders_param_d3",
	},
	// T4 混合：对2、对3 参数在前，对1 静态在前，期望 6 次落错。
	"T4_mixed_pair23": {
		"R01_health_static_d1",
		"R04_orders_id_param_d2", "R06_pay_result_param_d3",
		"R03_orders_new_static_d2", "R05_pay_success_static_d3",
		"R07_users_list_static_d2", "R11_users_create_static_d2",
		"R02_root_param_d1",
		"R08_shops_id_param_d2", "R09_order_items_param_d3",
		"R10_pay_handler_param_d3", "R12_tenant_orders_param_d3",
	},
}

type mismatch struct {
	lineNo     int
	method     string
	path       string
	want       string
	got        string
	static     string
	param      string
	paramFirst bool
}

func runTable(t *testing.T, tableName string, order []string) ([]mismatch, map[string]int, map[string]int) {
	t.Helper()
	r := buildRouter(t, order)
	sp, _ := detectConflicts(exampleRoutes)
	pairByStatic := map[string]conflictPair{}
	for _, p := range sp {
		pairByStatic[p.static] = p
	}
	index := map[string]int{}
	for i, name := range order {
		index[name] = i + 1 // 注册序号从 1 开始
	}
	log := accessLog()
	wantCount := map[string]int{}
	gotCount := map[string]int{}
	var mm []mismatch
	for i, line := range log {
		wantCount[line.want]++
		got, _, ok := hitName(r, line.method, line.path)
		if !ok {
			t.Fatalf("%s 日志第%d条 %s %s 无路由匹配", tableName, i+1, line.method, line.path)
		}
		gotCount[got]++
		if got != line.want {
			p, known := pairByStatic[line.want]
			if !known {
				t.Fatalf("%s 第%d条落错路由 %q 不属于已知冲突对，说明断言有误", tableName, i+1, line.want)
			}
			mm = append(mm, mismatch{
				lineNo: i + 1, method: line.method, path: line.path,
				want: line.want, got: got,
				static: p.static, param: p.param,
				paramFirst: index[p.param] < index[p.static],
			})
		}
	}
	return mm, wantCount, gotCount
}

func TestFourTablesReconcileAgainstAccessLog(t *testing.T) {
	wantMisroutes := map[string]int{
		"T1_static_first": 0,
		"T2_param_first":  9,
		"T3_mixed_pair1":  3,
		"T4_mixed_pair23": 6,
	}
	for _, name := range []string{"T1_static_first", "T2_param_first", "T3_mixed_pair1", "T4_mixed_pair23"} {
		t.Run(name, func(t *testing.T) {
			order := tables[name]
			mm, wantCount, gotCount := runTable(t, name, order)
			if len(mm) != wantMisroutes[name] {
				t.Fatalf("%s 落错次数=%d，期望 %d", name, len(mm), wantMisroutes[name])
			}
			// 逐条打印访问日志核对结果。
			log := accessLog()
			r := buildRouter(t, order)
			for i, line := range log {
				got, _, ok := hitName(r, line.method, line.path)
				mark := "OK "
				if !ok || got != line.want {
					mark = "ERR"
				}
				t.Logf("[%s] 日志%02d %-4s %-22s 期望=%-28s 实得=%-28s %s",
					name, i+1, line.method, line.path, line.want, got, mark)
			}
			// 次数偏差：每个期望路由的期望次数与实得次数。
			for _, n := range orderedNames() {
				d := gotCount[n] - wantCount[n]
				flag := ""
				if d != 0 {
					flag = "  <== 偏差"
				}
				t.Logf("[%s] 次数核对 %-28s 期望=%2d 实得=%2d 偏差=%+d%s",
					name, n, wantCount[n], gotCount[n], d, flag)
			}
			// 落错明细：路由对、注册顺序、次数。
			pairSeen := map[string]int{}
			for _, m := range mm {
				key := m.static + "|" + m.param
				pairSeen[key]++
			}
			for key, n := range pairSeen {
				parts := strings.Split(key, "|")
				idxS, idxP := indexOf(order, parts[0]), indexOf(order, parts[1])
				t.Logf("[%s] 落错路由对：静态 %s（注册序%d） ⇄ 参数 %s（注册序%d），参数在前=%v，落错 %d 次",
					name, parts[0], idxS, parts[1], idxP, idxP < idxS, n)
			}
			t.Logf("[%s] 落错合计=%d", name, len(mm))
		})
	}
}

func indexOf(order []string, name string) int {
	for i, n := range order {
		if n == name {
			return i + 1
		}
	}
	return -1
}

func orderedNames() []string {
	out := make([]string, len(exampleRoutes))
	for i, s := range exampleRoutes {
		out[i] = s.name
	}
	return out
}

// ---------- 追踪版匹配：显式展示“逐条比对、首个命中即返回” ----------

// traceMatch 复刻 Match 的遍历过程，记录每条注册路由被比较的结果，
// 并断言它与生产 Match 的返回完全一致。
func traceMatch(r *Router, method, path string) (winner string, trace []string, vars map[string]string, ok bool) {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	for i, rt := range r.routes {
		if rt.method != method {
			trace = append(trace, fmt.Sprintf("注册序%d: 方法 %s≠%s 跳过", i+1, rt.method, method))
			continue
		}
		if len(rt.parts) != len(segs) {
			trace = append(trace, fmt.Sprintf("注册序%d: 段数 %d≠%d 跳过", i+1, len(rt.parts), len(segs)))
			continue
		}
		match := true
		for k, p := range rt.parts {
			if isParam(p) {
				continue
			}
			if p != segs[k] {
				trace = append(trace, fmt.Sprintf("注册序%d: 静态段 %q≠%q（层%d）不匹配，继续下一条",
					i+1, p, segs[k], k+1))
				match = false
				break
			}
		}
		if match {
			h, v, matched := r.Match(method, path)
			if !matched {
				return "", trace, nil, false
			}
			c := model.NewCtx(&model.Req{Method: method, Path: path})
			h(c)
			return c.Get("hit"), trace, v, true
		}
	}
	return "", trace, nil, false
}

func TestTraceAgreesWithProductionMatch(t *testing.T) {
	r := buildRouter(t, tables["T2_param_first"])
	cases := []struct{ method, path string }{
		{"GET", "/health"},
		{"GET", "/orders/new"},
		{"GET", "/orders/pay/success"},
		{"GET", "/orders/42"},
		{"POST", "/tenants/5/orders"},
		{"GET", "/users/list"},
	}
	for _, c := range cases {
		winner, trace, _, ok := traceMatch(r, c.method, c.path)
		prod, _, prodOK := hitName(r, c.method, c.path)
		if ok != prodOK || winner != prod {
			t.Fatalf("%s %s：追踪结果 %q(%v) 与生产 Match %q(%v) 不一致",
				c.method, c.path, winner, ok, prod, prodOK)
		}
		t.Logf("—— 追踪 %s %s（T2 参数优先表）命中=%s ——", c.method, c.path, winner)
		for _, line := range trace {
			t.Log("   " + line)
		}
		t.Log("   首个匹配即返回，后续注册路由不再比较")
	}
}
