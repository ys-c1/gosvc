// 审计记录的排序字段与定序规则。
//
// 并发写同一实体时，落库顺序与真实发生顺序可能不一致，时间戳在同分辨率内
// 还会打平。审计回溯必须依赖“实体内部单调序号”，而不是时间戳。
package audit

import (
	"sort"
	"time"
)

// Record 是带单调序号的审计记录。
type Record struct {
	// EventID 全局唯一事件号，用于幂等去重与对账，不参与主排序。
	EventID string

	// EntityType 与 EntityID 共同划定序号的单调域：
	// 序号只在同一 (EntityType, EntityID) 内保证单调，不做全局单调，
	// 以免热点实体把全库写入串行化。
	EntityType string
	EntityID   string

	// Seq 在同一实体内严格单调递增，从 1 开始。允许有洞（丢事件不破坏定序）。
	// 它是审计回溯与导出对账的主排序键。
	Seq int64

	// OccurredAt 是事件发生时刻（UTC 纳秒精度）。只作辅助排序与跨实体时间线，
	// 不能单独定序：并发下同时间戳打平、时钟偏差、插入重排都会让它失真。
	OccurredAt time.Time

	Actor  string
	Action string
	Extra  map[string]string
}

// EntityKey 返回序号单调域的键。
func (r Record) EntityKey() string {
	return r.EntityType + "\x00" + r.EntityID
}

// OrderKey 是统一排序键：先按实体分区，再按实体内序号。
// 回溯查询与导出对账一律按此三元组排序。
func (r Record) OrderKey() (entityType, entityID string, seq int64) {
	return r.EntityType, r.EntityID, r.Seq
}

// Less 定义两条记录的全局先后：实体类型、实体标识、实体内序号。
func Less(a, b Record) bool {
	if a.EntityType != b.EntityType {
		return a.EntityType < b.EntityType
	}
	if a.EntityID != b.EntityID {
		return a.EntityID < b.EntityID
	}
	return a.Seq < b.Seq
}

// SortRecords 按排序键原地稳定排序。稳定排序保证同序号（理论上不应出现）
// 时仍保留落库先后，不会再引入额外乱序。
func SortRecords(rs []Record) {
	sort.SliceStable(rs, func(i, j int) bool { return Less(rs[i], rs[j]) })
}
