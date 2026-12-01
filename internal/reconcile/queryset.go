package reconcile

// 对账查询集合：所有参与同一次对账、必须落在同一快照上的查询。
//
// 为什么"需要同一快照的查询集合"恰好等于"参与对账的查询"：
// 对账的本质是把列表侧与导出侧的数字/明细放在同一个订单总体上比较。
// 集合中任何两个查询若落在不同快照，它们的结果差就混入了"两次读之间
// 新提交的订单"，对账差异不再等于数据错误，而等于快照时间差。
// 因此凡是其结果会进入对账比对的查询，都必须共享同一个快照；
// 不参与对账的查询（例如健康检查、单条详情）不在此集合内。

// 集合中的查询名。
const (
	QListPage2   = "order_list_page2"    // 订单列表第 2 页分页数据
	QListTotal   = "order_list_total"     // 订单列表总数（分页器展示）
	QExportTotal = "order_export_total"   // 后台导出总数（导出任务/对账数字）
	QExportRows  = "order_export_rows"    // 后台导出明细行（导出文件内容）
)

// PageSize 列表每页条数；第 2 页即 OFFSET 20。
const PageSize = 20

// ListPage 事故场景中用户查看的页码。
const ListPage = 2

// QueryKind 标识查询返回形态。
type QueryKind string

const (
	KindCount QueryKind = "count" // COUNT(*) 总数
	KindPage  QueryKind = "page"  // 分页行
	KindRows  QueryKind = "rows"  // 全量明细行
)

// QuerySpec 描述对账集合中的一个查询。
type QuerySpec struct {
	Name  string    `json:"name"`
	Label string    `json:"label"`
	Kind  QueryKind `json:"kind"`
	Side  string    `json:"side"` // 列表侧 / 导出侧
	Role  string    `json:"role"` // 它在对账比对中的用途
}

// ReconcileQuerySet 是参与对账的全部查询（顺序即执行顺序）。
// 修复方案要求：这四个查询在同一个 REPEATABLE READ 只读事务中执行，
// 从而共享一个快照（或等价地携带同一个 snapshot token / as-of 版本）。
var ReconcileQuerySet = []QuerySpec{
	{
		Name:  QListPage2,
		Label: "订单列表第 2 页",
		Kind:  KindPage,
		Side:  "列表侧",
		Role:  "用户在列表页实际看到的 20 行（OFFSET 20 LIMIT 20）",
	},
	{
		Name:  QListTotal,
		Label: "订单列表总数",
		Kind:  KindCount,
		Side:  "列表侧",
		Role:  "列表分页器/页面头部展示的总笔数",
	},
	{
		Name:  QExportTotal,
		Label: "后台导出总数",
		Kind:  KindCount,
		Side:  "导出侧",
		Role:  "后台导出任务记录并与列表核对的总笔数",
	},
	{
		Name:  QExportRows,
		Label: "后台导出明细行",
		Kind:  KindRows,
		Side:  "导出侧",
		Role:  "导出文件中的全部订单行，其行数应等于导出总数",
	},
}

// QueryResult 是一个查询在某个快照上的执行结果。
type QueryResult struct {
	Name        string    `json:"name"`
	Kind        QueryKind `json:"kind"`
	SnapshotCSN int64     `json:"snapshot_csn"`
	Count       int64     `json:"count,omitempty"`
	RowCount    int       `json:"row_count,omitempty"`
	RowIDs      []int64   `json:"row_ids,omitempty"`
}

// RunPinnedSet 在单个 RR 只读事务中执行整个对账集合：
// 首次读钉住快照后，四个查询看到完全相同的 CSN。
func RunPinnedSet(s *Store) []QueryResult {
	return runSetOnTx(s.Begin(RepeatableRead))
}

// RunRCSet 在一个 RC 事务中执行整个对账集合：
// 每条语句各自获取最新已提交快照（RC 的标准语义）。
func RunRCSet(s *Store) []QueryResult {
	return runSetOnTx(s.Begin(ReadCommitted))
}

// runSetOnTx 在给定事务上按集合定义依次执行全部查询。
func runSetOnTx(tx *Tx) []QueryResult {
	results := make([]QueryResult, 0, len(ReconcileQuerySet))
	for _, q := range ReconcileQuerySet {
		r := QueryResult{Name: q.Name, Kind: q.Kind, RowIDs: []int64{}}
		switch q.Kind {
		case KindCount:
			n, sn := tx.Count()
			r.Count = n
			r.SnapshotCSN = sn.CSN
		case KindPage:
			rows, sn := tx.Page(ListPage, PageSize)
			r.SnapshotCSN = sn.CSN
			r.RowCount = len(rows)
			for _, o := range rows {
				r.RowIDs = append(r.RowIDs, o.ID)
			}
		case KindRows:
			ids, sn := tx.AllIDs()
			r.SnapshotCSN = sn.CSN
			r.RowCount = len(ids)
			r.Count = int64(len(ids))
			r.RowIDs = ids
		}
		results = append(results, r)
	}
	return results
}

// SnapshotSpread 返回集合内各查询所用快照 CSN 的极差（max-min）。
// 0 表示整个集合落在同一快照；>0 表示集合跨越了若干次提交。
func SnapshotSpread(rs []QueryResult) int64 {
	if len(rs) == 0 {
		return 0
	}
	mn, mx := rs[0].SnapshotCSN, rs[0].SnapshotCSN
	for _, r := range rs[1:] {
		if r.SnapshotCSN < mn {
			mn = r.SnapshotCSN
		}
		if r.SnapshotCSN > mx {
			mx = r.SnapshotCSN
		}
	}
	return mx - mn
}

// HeadlineDiff 返回对账的两个头条数字之差：导出总数 - 列表总数。
// 同一快照下必为 0；跨快照时等于两个计数快照之间的提交笔数。
func HeadlineDiff(rs []QueryResult) int64 {
	var listTotal, exportTotal int64
	for _, r := range rs {
		switch r.Name {
		case QListTotal:
			listTotal = r.Count
		case QExportTotal:
			exportTotal = r.Count
		}
	}
	return exportTotal - listTotal
}

// QuerySetDoc 是查询集合的可序列化说明（写入 artifacts）。
type QuerySetDoc struct {
	Rule        string      `json:"rule"`
	Equivalence string      `json:"equivalence"`
	PageSize    int         `json:"page_size"`
	ListPage    int         `json:"list_page"`
	Queries     []QuerySpec `json:"queries"`
}

// QuerySetDocument 返回集合定义与约束说明。
func QuerySetDocument() QuerySetDoc {
	return QuerySetDoc{
		Rule: "四个查询必须在同一个 REPEATABLE READ 只读事务（或同一个 snapshot token / as-of 版本）中执行，共享同一快照。",
		Equivalence: "需要同一快照的查询集合 == 参与对账的查询集合：凡进入列表-导出比对的查询都在集合内；不参与对账的查询不在内。",
		PageSize:    PageSize,
		ListPage:    ListPage,
		Queries:     ReconcileQuerySet,
	}
}
