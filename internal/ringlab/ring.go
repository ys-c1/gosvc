package ringlab

import "fmt"

// edgeSpec 是一条边的人工语义规格（L=2..5 使用具名服务，便于报告叙述）。
type edgeSpec struct {
	from         string
	to           string
	route        string
	roleCN       string
	kind         EdgeKind
	criticalPath bool
	idempotent   bool
	asyncReason  string
}

// namedSpecs 给出四组主实验（L=2..5）的具名环拓扑。
//
// 统一的可异步化判据（NewRing 末尾据此落 Asyncable）：
//
//	Asyncable(e) = !CriticalPath(e) && Idempotent(e)
//
// 即：调用方不阻塞于该边的返回结果（事件/回调/通知语义），且投递可幂等
// 重投。规格表与下面的索引规则 i 为奇数或末边闭合回调 完全一致。
var namedSpecs = map[int][]edgeSpec{
	2: {
		{from: "order", to: "payment", route: "POST /v1/pay",
			roleCN: "订单→支付：同步扣款命令，用户请求必须拿到支付结果",
			kind:   KindRPC, criticalPath: true, idempotent: true,
			asyncReason: ""},
		{from: "payment", to: "order", route: "POST /v1/orders/:id/pay-result",
			roleCN: "支付→订单：支付结果回调，驱动订单状态机",
			kind:   KindEvent, criticalPath: false, idempotent: true,
			asyncReason: "回调/通知语义：支付方发完即走，订单侧以幂等键消费，可改消息异步"},
	},
	3: {
		{from: "order", to: "payment", route: "POST /v1/pay",
			roleCN: "订单→支付：支付命令（关键路径）",
			kind:   KindRPC, criticalPath: true, idempotent: true, asyncReason: ""},
		{from: "payment", to: "ledger", route: "POST /v1/ledger/entries",
			roleCN: "支付→账务：支付成功事件，记账最终一致即可",
			kind:   KindEvent, criticalPath: false, idempotent: true,
			asyncReason: "领域事件：支付授权成功后即可应答，记账经消息队列异步落账"},
		{from: "ledger", to: "order", route: "POST /v1/orders/:id/settled",
			roleCN: "账务→订单：结算完成回调",
			kind:   KindEvent, criticalPath: false, idempotent: true,
			asyncReason: "回调通知：可异步投递并幂等去重"},
	},
	4: {
		{from: "order", to: "payment", route: "POST /v1/pay",
			roleCN: "订单→支付：支付命令（关键路径）",
			kind:   KindRPC, criticalPath: true, idempotent: true, asyncReason: ""},
		{from: "payment", to: "ledger", route: "POST /v1/ledger/entries",
			roleCN: "支付→账务：支付完成事件",
			kind:   KindEvent, criticalPath: false, idempotent: true,
			asyncReason: "领域事件：异步记账，失败可重投且幂等"},
		{from: "ledger", to: "inventory", route: "POST /v1/inventory/reserve",
			roleCN: "账务→库存：入账前同步预留库存并等待结果",
			kind:   KindRPC, criticalPath: true, idempotent: true, asyncReason: ""},
		{from: "inventory", to: "order", route: "POST /v1/orders/:id/stock-confirmed",
			roleCN: "库存→订单：库存确认回调",
			kind:   KindEvent, criticalPath: false, idempotent: true,
			asyncReason: "回调通知：库存确认后异步通知订单，幂等消费"},
	},
	5: {
		{from: "order", to: "payment", route: "POST /v1/pay",
			roleCN: "订单→支付：支付命令（关键路径）",
			kind:   KindRPC, criticalPath: true, idempotent: true, asyncReason: ""},
		{from: "payment", to: "ledger", route: "POST /v1/ledger/entries",
			roleCN: "支付→账务：支付完成事件",
			kind:   KindEvent, criticalPath: false, idempotent: true,
			asyncReason: "领域事件：异步记账"},
		{from: "ledger", to: "inventory", route: "POST /v1/inventory/reserve",
			roleCN: "账务→库存：同步预留库存",
			kind:   KindRPC, criticalPath: true, idempotent: true, asyncReason: ""},
		{from: "inventory", to: "risk", route: "POST /v1/risk/check",
			roleCN: "库存→风控：履约触发风控复核事件",
			kind:   KindEvent, criticalPath: false, idempotent: true,
			asyncReason: "风控复核可异步：下单后异步扫描，结论再回调"},
		{from: "risk", to: "order", route: "POST /v1/orders/:id/risk-verdict",
			roleCN: "风控→订单：风控结论回调",
			kind:   KindEvent, criticalPath: false, idempotent: true,
			asyncReason: "回调通知：结论事件异步投递、幂等处理"},
	},
}

// genericRoles 为 L=6..10 闭式扫描提供通用角色标签（判据规则不变）。
var genericRoles = []string{
	"入口→下游：同步命令",
	"下游→平台：完成事件",
	"平台→依赖：同步查询",
	"依赖→平台：状态事件",
	"平台→支撑：同步命令",
	"支撑→平台：通知事件",
	"平台→网关：同步校验",
	"网关→入口：结果回调",
	"入口→审计：同步落痕",
	"审计→入口：确认事件",
}

// NewRing 构造长度 L 的有向环。L=2..5 使用具名拓扑；其余长度使用同一
// 可异步化判据的通用拓扑（用于 L=2..10 指数扫描）。
func NewRing(L int) *Ring {
	if L < 2 {
		panic(fmt.Sprintf("ringlab: 环长 L 必须 >= 2，got %d", L))
	}
	r := &Ring{Length: L}
	specs, named := namedSpecs[L]
	for i := 0; i < L; i++ {
		var sp edgeSpec
		if named {
			sp = specs[i]
		} else {
			from := fmt.Sprintf("svc%d", i)
			to := fmt.Sprintf("svc%d", (i+1)%L)
			// 统一索引规则：奇数位为事件边；末边恒为闭合回调事件。
			event := i%2 == 1 || i == L-1
			kind := KindRPC
			reason := ""
			if event {
				kind = KindEvent
				reason = "事件/回调语义：调用方不阻塞于结果，可改异步并幂等重投"
			}
			sp = edgeSpec{
				from: from, to: to,
				route:        fmt.Sprintf("POST /v1/node/%d/call", i),
				roleCN:       genericRoles[i%len(genericRoles)],
				kind:         kind,
				criticalPath: !event,
				idempotent:   true,
				asyncReason:  reason,
			}
		}
		r.Nodes = append(r.Nodes, sp.from)
		asyncable := !sp.criticalPath && sp.idempotent
		r.Edges = append(r.Edges, Edge{
			ID:           fmt.Sprintf("e%d", i),
			Index:        i,
			From:         sp.from,
			To:           sp.to,
			Route:        sp.route,
			RoleCN:       sp.roleCN,
			Kind:         sp.kind,
			CriticalPath: sp.criticalPath,
			Idempotent:   sp.idempotent,
			Asyncable:    asyncable,
			AsyncReason:  sp.asyncReason,
		})
	}
	return r
}

// AsyncableEdges 返回环上所有“可异步化”的边 —— 即题面定义的必须断开集合。
func (r *Ring) AsyncableEdges() []Edge {
	var out []Edge
	for _, e := range r.Edges {
		if e.Asyncable {
			out = append(out, e)
		}
	}
	return out
}

// CutSetIDs 返回必须断开的边集合 ID（修复方案：所有可异步化边断同步、改异步）。
func (r *Ring) CutSetIDs() []string {
	es := r.AsyncableEdges()
	ids := make([]string, 0, len(es))
	for _, e := range es {
		ids = append(ids, e.ID)
	}
	return ids
}

// MarkCuts 把 cutIDs 中的边标记为 Cut=true（修复方案落地后）。
func (r *Ring) MarkCuts(cutIDs map[string]bool) {
	for i := range r.Edges {
		r.Edges[i].Cut = cutIDs[r.Edges[i].ID]
	}
}

// adjacency 构造邻接表（只保留给定边集）。
func adjacency(nodes []string, edges []Edge) map[string][]string {
	adj := make(map[string][]string, len(nodes))
	for _, n := range nodes {
		adj[n] = nil
	}
	for _, e := range edges {
		adj[e.From] = append(adj[e.From], e.To)
	}
	return adj
}

// HasCycle 用三色 DFS 判定有向图是否含至少一个有向环。
func HasCycle(nodes []string, edges []Edge) bool {
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := make(map[string]int, len(nodes))
	for _, n := range nodes {
		color[n] = white
	}
	adj := adjacency(nodes, edges)
	var dfs func(u string) bool
	dfs = func(u string) bool {
		color[u] = gray
		for _, v := range adj[u] {
			switch color[v] {
			case gray:
				return true // 回边 → 有环
			case white:
				if dfs(v) {
					return true
				}
			}
		}
		color[u] = black
		return false
	}
	for _, n := range nodes {
		if color[n] == white && dfs(n) {
			return true
		}
	}
	return false
}

// CycleBreakTable 对环上每条边逐一做“删除该边后是否仍有环”的判定。
// 对纯环 R_L，删除任意一条边都得到一条有向路径（DAG），故结果全为 false。
func CycleBreakTable(r *Ring) map[string]bool {
	out := make(map[string]bool, len(r.Edges))
	for _, drop := range r.Edges {
		kept := make([]Edge, 0, len(r.Edges)-1)
		for _, e := range r.Edges {
			if e.ID != drop.ID {
				kept = append(kept, e)
			}
		}
		out[drop.ID] = HasCycle(r.Nodes, kept) // true 表示仍有环
	}
	return out
}

// HasCycleAfterCutSet 判定删除 cutIDs 后的同步边图是否还有环。
func HasCycleAfterCutSet(r *Ring, cutIDs map[string]bool) bool {
	kept := make([]Edge, 0, len(r.Edges))
	for _, e := range r.Edges {
		if !cutIDs[e.ID] {
			kept = append(kept, e)
		}
	}
	return HasCycle(r.Nodes, kept)
}
