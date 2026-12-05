package report

import "fmt"

// Row 是一张报表在某组数据集上的核对结果。
type Row struct {
	Group        string  // 组别标识，例如“一成删除”
	DeleteRatio  float64 // 该组删除比例
	QueryID      string
	QueryName    string
	External     bool
	Old          int // 旧口径计数（不过滤删除标记）
	Unified      int // 统一口径计数（强制 deleted=false）
	DeletedMatch int // 满足谓词且删除标记为真的行数
	Reference    int // 基准：未删行上独立重算的结果
}

// OldDeviation 是旧口径相对基准的条数偏差；统一口径偏差始终为 0。
func (r Row) OldDeviation() int { return r.Old - r.Reference }

// UnifiedDeviation 是统一口径相对基准的条数偏差，用于自证口径统一后能对上。
func (r Row) UnifiedDeviation() int { return r.Unified - r.Reference }

// Reconcile 对一张报表执行三口径核对。reference 由调用方在未删行上独立重算，
// 不允许复用 CountUnified，避免“自己证自己”。
func Reconcile(rows []Product, q Query, group string, ratio float64, reference int) Row {
	return Row{
		Group:        group,
		DeleteRatio:  ratio,
		QueryID:      q.ID,
		QueryName:    q.Name,
		External:     q.External,
		Old:          CountOld(rows, q),
		Unified:      CountUnified(rows, q),
		DeletedMatch: CountDeletedMatching(rows, q),
		Reference:    reference,
	}
}

// ReferenceOnActive 在未删行上独立重算报表计数，作为核对基准。
// 实现刻意用最朴素的循环，与两个计数执行器互不共用代码。
func ReferenceOnActive(rows []Product, q Query) int {
	n := 0
	for _, p := range rows {
		if p.Deleted {
			continue
		}
		ok := true
		if q.Pred != nil {
			ok = q.Pred(p)
		}
		if ok {
			n++
		}
	}
	return n
}

// Mismatch 描述一条对不上的核对记录：比例、集合归属与条数偏差。
type Mismatch struct {
	Group       string
	DeleteRatio float64
	QueryID     string
	QueryName   string
	InExternal  bool // 是否落在“必须带过滤的查询集合 S”内
	Deviation   int  // 条数偏差（口径值 − 基准值）
}

func (m Mismatch) String() string {
	scope := "集合S内"
	if !m.InExternal {
		scope = "集合S外"
	}
	return fmt.Sprintf("比例%.0f%% %s 报表%s《%s》偏差%d条",
		m.DeleteRatio*100, scope, m.QueryID, m.QueryName, m.Deviation)
}

// CheckOld 找出旧口径下所有对不上的报表。
func CheckOld(rs []Row) []Mismatch {
	var out []Mismatch
	for _, r := range rs {
		if d := r.OldDeviation(); d != 0 {
			out = append(out, Mismatch{
				Group: r.Group, DeleteRatio: r.DeleteRatio,
				QueryID: r.QueryID, QueryName: r.QueryName,
				InExternal: r.External, Deviation: d,
			})
		}
	}
	return out
}

// CheckUnified 找出统一口径下对不上的报表；口径真正统一时应返回空。
func CheckUnified(rs []Row) []Mismatch {
	var out []Mismatch
	for _, r := range rs {
		if d := r.UnifiedDeviation(); d != 0 {
			out = append(out, Mismatch{
				Group: r.Group, DeleteRatio: r.DeleteRatio,
				QueryID: r.QueryID, QueryName: r.QueryName,
				InExternal: r.External, Deviation: d,
			})
		}
	}
	return out
}
