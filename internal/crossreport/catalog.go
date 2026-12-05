// Package crossreport 是「跨库报表应用侧拼接」的确定性证据实验室。
//
// 题面场景：报表要同时读交易、库存、会员等多个库，现状是应用里 for 循环逐库查询、
// 拿到结果后在内存里做关联与排序，没有跨库聚合层。本包用标准库实现三件可执行的
// 证据：
//
//  1. SerialRunner：复刻现状的串行循环拼接，证明单报表耗时 == 各库慢查询耗时之和；
//  2. ParallelRunner：goroutine 并行下发，证明耗时 == 最慢一路，并由仪表化连接池
//     量化连接占用放大；
//  3. AggLayer：把必须走聚合层的报表集合 S 收敛成「一次应用→聚合层调用」，
//     关联/排序/事务边界下沉。
//
// 所有分支查询的服务耗时来自 BuildDataset 生成的确定性慢查询日志记录（固定种子 +
// 显式锚点慢查询），执行时用真实 time.Sleep 与真实 goroutine/连接池跑墙钟。
package crossreport

// DBID 是报表域内一个物理库的标识。
type DBID string

const (
	// DBTrade 交易库（订单/支付/流水）。
	DBTrade DBID = "trade"
	// DBInventory 库存库（库存/周转/缺货）。
	DBInventory DBID = "inventory"
	// DBMember 会员库（会员/等级/RFM）。
	DBMember DBID = "member"
	// DBMarketing 营销库（活动/券/ROI）。
	DBMarketing DBID = "marketing"
	// DBSettlement 结算库（对账/结算）。
	DBSettlement DBID = "settlement"
)

// DB 描述一个物理库。
type DB struct {
	ID   DBID   `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// DBCatalog 是按「接入顺序」排列的五库目录。四组库数 G_K 取其前 K 个前缀：
// G2={交易,库存}，G3={交易,库存,会员}（即题面生产三库），G4 加营销，G5 加结算。
var DBCatalog = []DB{
	{ID: DBTrade, Name: "交易库", Role: "订单、支付、交易流水"},
	{ID: DBInventory, Name: "库存库", Role: "库存余量、周转、缺货"},
	{ID: DBMember, Name: "会员库", Role: "会员档案、等级、消费标签"},
	{ID: DBMarketing, Name: "营销库", Role: "活动、优惠券、投放 ROI"},
	{ID: DBSettlement, Name: "结算库", Role: "对账、结算、资金链路"},
}

// DBName 返回库的中文名。
func DBName(id DBID) string {
	for _, d := range DBCatalog {
		if d.ID == id {
			return d.Name
		}
	}
	return string(id)
}

// GroupKs 是题面要求的四组库数；示例锚点 2 与 5 是首尾两组。
var GroupKs = []int{2, 3, 4, 5}

// Roster 返回第 K 组拓扑激活的库（目录前缀）。
func Roster(k int) []DBID {
	out := make([]DBID, 0, k)
	for i := 0; i < k && i < len(DBCatalog); i++ {
		out = append(out, DBCatalog[i].ID)
	}
	return out
}

// GroupLabel 如 G3。
func GroupLabel(k int) string { return "G" + itoa(k) }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// 实验口径常量。
const (
	// Seed 固定数据集种子，保证日志与所有数字可复现。
	Seed uint64 = 20261206
	// SlowThresholdMS 慢查询阈值：本数据集每条分支都 ≥ 该值，全部进入慢查询日志。
	SlowThresholdMS = 100
	// ReportDeadlineMS 对外报表接口超时/SLA（1500ms）。
	ReportDeadlineMS = 1500
	// AggOverheadMS 聚合层单次调用的固定编排开销（在分支耗时之外）。
	AggOverheadMS = 8
	// DefaultPoolCap 矩阵与常规实验的每库连接池容量（充足，不触发排队）。
	DefaultPoolCap = 32
	// AggPoolCap 应用→聚合层连接池容量。
	AggPoolCap = 64
)

// Report 是一张对外报表的定义。
type Report struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Desc string `json:"desc"`
	// Assocs 是该报表业务语义上必须关联的库（按接入顺序的前缀或单库）。
	Assocs []DBID `json:"assocs"`
	// SemanticGroupK 是该报表跨库宽度对应的库数组别：
	// 跨库报表的 Assocs 恰为 Roster(SemanticGroupK)；单库报表为 0。
	SemanticGroupK int `json:"semantic_group_k"`
}

// Arity 返回语义关联库数。
func (r Report) Arity() int { return len(r.Assocs) }

// CrossDB 判定报表是否跨库关联（≥2 个库）。
func (r Report) CrossDB() bool { return len(r.Assocs) >= 2 }

// InAggSet 判定该报表是否属于必须走聚合层的集合 S。
func (r Report) InAggSet() bool { return r.CrossDB() }

// ReportCatalog 返回题面指定的 8 张报表。
//
// 设计上 8 张报表中 3 张是单库报表（R01–R03，作为「不必进聚合层」的边界对照），
// 5 张是跨库关联报表（R04–R08），其关联宽度恰好覆盖 2/2/3/4/5 五个库数锚点中的
// 2、3、4、5（R04/R05 同属宽度 2 的 G2）。
func ReportCatalog() []Report {
	return []Report{
		{
			ID: "R01", Name: "交易流水日报",
			Desc:   "当日订单与支付流水汇总，只查交易库",
			Assocs: []DBID{DBTrade}, SemanticGroupK: 0,
		},
		{
			ID: "R02", Name: "库存周转日报",
			Desc:   "库存余量与周转天数，只查库存库",
			Assocs: []DBID{DBInventory}, SemanticGroupK: 0,
		},
		{
			ID: "R03", Name: "会员等级分布",
			Desc:   "会员等级与新增分布，只查会员库",
			Assocs: []DBID{DBMember}, SemanticGroupK: 0,
		},
		{
			ID: "R04", Name: "动销库存联动报表",
			Desc:   "交易动销 × 库存余量联动，关联交易+库存两库",
			Assocs: Roster(2), SemanticGroupK: 2,
		},
		{
			ID: "R05", Name: "缺货损失销售报表",
			Desc:   "缺货 SKU 对应的交易损失，关联库存+交易两库",
			Assocs: Roster(2), SemanticGroupK: 2,
		},
		{
			ID: "R06", Name: "会员消费与库存偏好报表",
			Desc:   "会员消费 × 交易明细 × 库存深度，关联交易+库存+会员三库（题面生产三库场景）",
			Assocs: Roster(3), SemanticGroupK: 3,
		},
		{
			ID: "R07", Name: "营销活动全链路 ROI 报表",
			Desc:   "活动投放 × 会员转化 × 交易成交 × 库存履约，关联四库",
			Assocs: Roster(4), SemanticGroupK: 4,
		},
		{
			ID: "R08", Name: "大促经营全景看板",
			Desc:   "交易/库存/会员/营销/结算五库全链路看板，关联五库（K=5 锚点）",
			Assocs: Roster(5), SemanticGroupK: 5,
		},
	}
}

// AggregationSet 返回必须走聚合层的查询集合 S：
// 规则——报表业务语义关联 ≥2 个物理库即属于 S。集合元素是报表查询 ID。
//
// 基数恒等式由 TestAggregationSetCardinality 钉死：
//
//	len(S) == 目录中跨库关联报表数 == 5
func AggregationSet(reports []Report) []Report {
	var s []Report
	for _, r := range reports {
		if r.InAggSet() {
			s = append(s, r)
		}
	}
	return s
}

// AggSetIDs 返回 S 的查询 ID 列表。
func AggSetIDs(reports []Report) []string {
	s := AggregationSet(reports)
	ids := make([]string, 0, len(s))
	for _, r := range s {
		ids = append(ids, r.ID)
	}
	return ids
}

// ReportByID 在目录中查找报表。
func ReportByID(reports []Report, id string) (Report, bool) {
	for _, r := range reports {
		if r.ID == id {
			return r, true
		}
	}
	return Report{}, false
}
