package dbsim

// QueryType 是可识别的查询类型。规则集的规则数恒等于类型数。
type QueryType int

const (
	QTReport QueryType = iota // 报表只读聚合查询（慢、可容忍延迟）
	QTWrite                   // 下单写（INSERT/UPDATE）
	QTTxRead                  // 下单事务内的一致性读（读己之写）
)

// AllTypes 列出全部可识别查询类型。
func AllTypes() []QueryType { return []QueryType{QTReport, QTWrite, QTTxRead} }

// String 给出类型名。
func (t QueryType) String() string {
	switch t {
	case QTReport:
		return "report_select"
	case QTWrite:
		return "order_write"
	case QTTxRead:
		return "tx_read"
	}
	return "unknown"
}

// 目标池。
const (
	Primary = "primary"
	Replica = "replica"
)

// Rule 把一种查询类型路由到一个连接池。
type Rule struct {
	Type   QueryType
	Target string
	Why    string
}

// Rules 返回完整规则集：每个可识别类型恰好一条，规则数 == 类型数。
// split=false 是现状（全部走主库）；split=true 是读写分离（报表走只读库）。
func Rules(split bool) []Rule {
	reportTarget := Primary
	reportWhy := "现状：只读报表也占主库写连接"
	if split {
		reportTarget = Replica
		reportWhy = "只读聚合，可容忍复制延迟，路由到只读库"
	}
	return []Rule{
		{Type: QTReport, Target: reportTarget, Why: reportWhy},
		{Type: QTWrite, Target: Primary, Why: "写必须落主库"},
		{Type: QTTxRead, Target: Primary, Why: "事务内读需读己之写，不能走延迟副本"},
	}
}

// Route 在规则集里查类型对应的目标池名；缺规则时兜底主库。
func Route(rules []Rule, t QueryType) string {
	for _, r := range rules {
		if r.Type == t {
			return r.Target
		}
	}
	return Primary
}
