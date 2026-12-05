package report

// MonthlySnapshot 是一张已发布月报的冻结快照。
//
// 历史报表一旦发布即成为对外承诺，不能因为底层查询口径修复而被静默改写，
// 否则同一期月报会出现两个互相矛盾的数字。修复后的实时重算结果只能与快照
// 并列存放，并在对账附注里披露差异。
type MonthlySnapshot struct {
	Month       string
	ReportID    string
	ReportName  string
	PublishedAt string // 发布时间
	OldValue    int    // 发布时旧口径冻结值
}

// Freeze 按旧口径生成并冻结一期月报。
func Freeze(month string, q Query, rows []Product, publishedAt string) MonthlySnapshot {
	return MonthlySnapshot{
		Month:       month,
		ReportID:    q.ID,
		ReportName:  q.Name,
		PublishedAt: publishedAt,
		OldValue:    CountOld(rows, q),
	}
}

// Conflict 描述一期已发布月报与口径修复后重算值之间的冲突。
type Conflict struct {
	Month        string
	ReportID     string
	ReportName   string
	Published    int // 已发布冻结值（旧口径）
	Recalculated int // 修复后按统一口径重算值
	Delta        int // 重算值 − 发布值，即被剔除的删除行数
}

// MonthlyConflict 对照冻结快照与修复后的统一口径重算结果。
func MonthlyConflict(s MonthlySnapshot, rows []Product, q Query) Conflict {
	recalc := CountUnified(rows, q)
	return Conflict{
		Month:        s.Month,
		ReportID:     s.ReportID,
		ReportName:   s.ReportName,
		Published:    s.OldValue,
		Recalculated: recalc,
		Delta:        recalc - s.OldValue,
	}
}
