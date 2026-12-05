// Package degrade 分析“主链路超时后接口降级返回旧缓存”这一行为的数据新鲜度后果。
//
// 三个可独立复核的结论：
//
//  1. 旧值错误率 = 数据变化率 × 缓存年龄（一阶）。精确形式是泊松过程的
//     p(A) = 1 - e^{-λA}；线性式只在 λA 较小的定义域内成立，超出后必须
//     以精确式为准，并把偏差写出来（见 rates.go 与四组对账）。
//  2. 加时间标记（as-of / age / Warning）让用户自行判断旧值，但不能消除
//     降级本身；它把每一条降级响应的“降级暴露”固定为 1，因而在低旧值
//     率场景下会降低信任，在高旧值率场景下才因减少误判而挽回信任。
//  3. 可降级接口集合只能等于“数据可容忍陈旧的读接口”集合，多一个都
//     不合法。本包把 10 个接口及其容忍年龄显式列出，集合大小由谓词
//     计数而非人工挑选，测试逐接口验证成员关系。
package degrade

import (
	"fmt"
	"time"
)

// DataClass 标注接口数据的业务性质，用于解释为什么某接口不能被降级。
type DataClass string

const (
	// ClassTolerant 表示可容忍一定年龄旧值的派生/展示类数据。
	ClassTolerant DataClass = "tolerant"
	// ClassAuthoritative 表示价格、库存、余额、交易状态等权威数据。
	// 它们的容忍年龄为 0：任何旧值都是业务错误，不是“新鲜度折中”。
	ClassAuthoritative DataClass = "authoritative"
	// ClassWrite 表示有副作用的写接口，任何情况下都不进入可降级集合。
	ClassWrite DataClass = "write"
)

// Interface 是一个接口及其数据新鲜度属性。
type Interface struct {
	ID           string        `json:"id"`
	Method       string        `json:"method"`
	Path         string        `json:"path"`
	Class        DataClass     `json:"class"`
	ReadOnly     bool          `json:"read_only"`
	Tolerance    time.Duration `json:"tolerance"`      // 数据可容忍的最大缓存年龄
	ChangePerMin float64       `json:"change_per_min"` // 业务数据变化速率（次/分钟）
	Traffic      int           `json:"traffic"`        // 一次降级窗口内的降级读数
	Note         string        `json:"note"`
}

// Interfaces 是题目要求的 10 个接口：9 个读接口 + 1 个写接口作为负对照。
//
// 容忍年龄取 0 的三项（价格、库存、订单状态）是权威数据：即使缓存只旧
// 一分钟，返回给用户的也可能是已经变化的业务事实，因此不进入任何
// 正年龄的可降级集合。写接口 pay 只是证明“读接口数”这个谓词不能被
// 替换成“接口数”：它永远不会被计入。
var Interfaces = []Interface{
	{ID: "price", Method: "GET", Path: "/v1/price/quote", Class: ClassAuthoritative, ReadOnly: true, Tolerance: 0, ChangePerMin: 0.05, Traffic: 300_000, Note: "价格是结算依据，旧价即错价（本次事故接口）"},
	{ID: "inventory", Method: "GET", Path: "/v1/inventory/level", Class: ClassAuthoritative, ReadOnly: true, Tolerance: 0, ChangePerMin: 1.0, Traffic: 150_000, Note: "库存秒级变化，旧库存会导致超卖"},
	{ID: "order_status", Method: "GET", Path: "/v1/order/status", Class: ClassAuthoritative, ReadOnly: true, Tolerance: 0, ChangePerMin: 0.02, Traffic: 80_000, Note: "交易状态是用户下一步操作的依据"},
	{ID: "search", Method: "GET", Path: "/v1/search/results", Class: ClassTolerant, ReadOnly: true, Tolerance: 10 * time.Minute, ChangePerMin: 0.005, Traffic: 150_000, Note: "搜索结果允许一个索引周期（10m）内的陈旧"},
	{ID: "recommendations", Method: "GET", Path: "/v1/catalog/recommendations", Class: ClassTolerant, ReadOnly: true, Tolerance: 30 * time.Minute, ChangePerMin: 0.01, Traffic: 100_000, Note: "推荐位允许半小时陈旧"},
	{ID: "shipping_eta", Method: "GET", Path: "/v1/shipping/eta", Class: ClassTolerant, ReadOnly: true, Tolerance: 30 * time.Minute, ChangePerMin: 0.01, Traffic: 30_000, Note: "预计到达时间允许半小时陈旧"},
	{ID: "reviews", Method: "GET", Path: "/v1/reviews/list", Class: ClassTolerant, ReadOnly: true, Tolerance: 60 * time.Minute, ChangePerMin: 0.002, Traffic: 80_000, Note: "评论列表允许一小时陈旧"},
	{ID: "profile", Method: "GET", Path: "/v1/profile/summary", Class: ClassTolerant, ReadOnly: true, Tolerance: 60 * time.Minute, ChangePerMin: 0.001, Traffic: 50_000, Note: "用户资料摘要允许一小时陈旧"},
	{ID: "analytics", Method: "GET", Path: "/v1/analytics/metrics", Class: ClassTolerant, ReadOnly: true, Tolerance: 60 * time.Minute, ChangePerMin: 0.0005, Traffic: 20_000, Note: "内部看板指标允许一小时陈旧"},
	{ID: "pay", Method: "POST", Path: "/v1/orders/:id/pay", Class: ClassWrite, ReadOnly: false, Tolerance: 0, ChangePerMin: 0, Traffic: 0, Note: "写接口有副作用且依赖幂等，任何降级都非法"},
}

// Lookup 按 ID 找接口定义。
func Lookup(id string) (Interface, bool) {
	for _, i := range Interfaces {
		if i.ID == id {
			return i, true
		}
	}
	return Interface{}, false
}

// Set 是一个具名的可降级接口集合。
type Set struct {
	ID  string        `json:"id"`
	Age time.Duration `json:"age"`
	IDs []string      `json:"ids"`
}

// Len 返回集合大小。
func (s Set) Len() int { return len(s.IDs) }

// Contains 报告接口是否在集合中。
func (s Set) Contains(id string) bool {
	for _, x := range s.IDs {
		if x == id {
			return true
		}
	}
	return false
}

// AgeLabel 把缓存年龄写成 m 分钟形式。
func AgeLabel(d time.Duration) string {
	m := int(d / time.Minute)
	return fmt.Sprintf("%dm", m)
}

// ToleratesAt 报告接口的数据是否可容忍 age 的陈旧。
// 这是“可降级”的唯一判据，不含任何人工白名单：
//
//	可降级(i, A) ⇔ i.ReadOnly ∧ i.Method == "GET" ∧ i.Tolerance ≥ A
func ToleratesAt(i Interface, age time.Duration) bool {
	return i.ReadOnly && i.Method == "GET" && i.Tolerance >= age
}

// CountTolerantReads 逐接口计数“数据可容忍 age 陈旧的读接口数”。
// 它与 EligibleSet(age) 的大小必须恒等；测试独立地重算这个计数。
func CountTolerantReads(age time.Duration) int {
	n := 0
	for _, i := range Interfaces {
		if ToleratesAt(i, age) {
			n++
		}
	}
	return n
}

// EligibleSet 返回 age 下唯一合法的可降级集合：
// {i ∈ 10 个接口 | i 是读接口且数据可容忍 age 陈旧}。
func EligibleSet(age time.Duration) Set {
	s := Set{ID: "S" + AgeLabel(age), Age: age}
	for _, i := range Interfaces {
		if ToleratesAt(i, age) {
			s.IDs = append(s.IDs, i.ID)
		}
	}
	return s
}

// WithID 复制集合并换一个名称，用于构造错误配置的对照。
func (s Set) WithID(id string) Set {
	cp := s
	cp.ID = id
	cp.IDs = append([]string(nil), s.IDs...)
	return cp
}

// Add 返回加入接口后的新集合（用于复现事故里“多放了一个价格接口”的配置）。
func (s Set) Add(id string) Set {
	cp := s.WithID(s.ID)
	if !cp.Contains(id) {
		cp.IDs = append(cp.IDs, id)
	}
	return cp
}

// ViolationKind 是集合校验的违规类别。
type ViolationKind string

const (
	ViolationUnknown   ViolationKind = "unknown_interface"
	ViolationWrite     ViolationKind = "write_or_non_get"
	ViolationTolerance ViolationKind = "tolerance_exceeded"
	ViolationMissing   ViolationKind = "missing_eligible"
)

// Violation 是一条集合违规：哪个接口、为什么。
type Violation struct {
	Kind        ViolationKind `json:"kind"`
	InterfaceID string        `json:"interface_id"`
	Detail      string        `json:"detail"`
}

// Validate 严格校验一个集合是否等于 EligibleSet(s.Age)。
// 既检查“多放了”（成员不满足谓词），也检查“漏放了”（满足谓词的没进集合）。
// 只有返回空切片时，集合才等于“数据可容忍陈旧的读接口数”。
func Validate(s Set) []Violation {
	var vs []Violation
	for _, id := range s.IDs {
		i, ok := Lookup(id)
		if !ok {
			vs = append(vs, Violation{ViolationUnknown, id, "接口不在 10 个接口清单内"})
			continue
		}
		if !i.ReadOnly || i.Method != "GET" {
			vs = append(vs, Violation{ViolationWrite, id, "写接口或非 GET 接口不可降级"})
			continue
		}
		if i.Tolerance < s.Age {
			vs = append(vs, Violation{ViolationTolerance, id,
				fmt.Sprintf("容忍 %s < 缓存年龄 %s", AgeLabel(i.Tolerance), AgeLabel(s.Age))})
		}
	}
	elig := EligibleSet(s.Age)
	for _, id := range elig.IDs {
		if !s.Contains(id) {
			vs = append(vs, Violation{ViolationMissing, id, "满足谓词却未进集合"})
		}
	}
	return vs
}

// SetEqualEligible 是 Validate 的布尔形式。
func SetEqualEligible(s Set) bool { return len(Validate(s)) == 0 }
