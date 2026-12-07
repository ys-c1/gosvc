// 实体内部单调序号与按序号回溯。
//
// 同一实体（如一笔订单）的事务可能并发/乱序落库，时间戳在同分辨率下还会
// 打平，回溯“谁先谁后”不能靠时间戳。每条审计行在追加时领取一个
// 仅在该 (EntityType, EntityID) 域内严格单调的 Seq（从 1 开始，允许有洞），
// 回溯统一按 (entity_type, entity_id, seq) 排序。
//
// 序号不做全局单调：不同实体之间没有先后审计语义，全局锁只会把热点实体的
// 写入串行化。每个实体一把独立锁，实体间完全并行。
package audit

import (
	"sort"
	"sync"

	"gosvc/internal/model"
)

// EntitySeq 是按实体发号的内存序号器：每个实体域独立高水位。
type EntitySeq struct {
	mu    sync.Mutex
	high  map[string]int64
	locks map[string]*sync.Mutex
}

// NewEntitySeq 建序号器。
func NewEntitySeq() *EntitySeq {
	return &EntitySeq{high: map[string]int64{}, locks: map[string]*sync.Mutex{}}
}

func seqDomain(entityType, entityID string) string { return entityType + "\x00" + entityID }

func (s *EntitySeq) lockFor(domain string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	mu, ok := s.locks[domain]
	if !ok {
		mu = &sync.Mutex{}
		s.locks[domain] = mu
	}
	return mu
}

// Next 为指定实体领取下一个序号。同实体调用串行、序号严格递增；
// 不同实体互不阻塞。
func (s *EntitySeq) Next(entityType, entityID string) (int64, error) {
	if entityType == "" || entityID == "" {
		return 0, model.ErrBadRequest
	}
	domain := seqDomain(entityType, entityID)
	mu := s.lockFor(domain)
	mu.Lock()
	defer mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.high[domain]++
	return s.high[domain], nil
}

// High 返回某实体当前高水位（未发过号为 0）。
func (s *EntitySeq) High(entityType, entityID string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.high[seqDomain(entityType, entityID)]
}

// Bootstrap 用历史链的最大序号回填水位（冷启动/迁移场景），只增不减。
func (s *EntitySeq) Bootstrap(high map[string]int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range high {
		if v > s.high[k] {
			s.high[k] = v
		}
	}
}

// EntityLog 收集事务审计行并按实体分配序号，提供按序号回溯。
type EntityLog struct {
	seq   *EntitySeq
	mu    sync.RWMutex
	rows  []AuditRow
	byEnt map[string][]int // 实体域 → rows 下标
}

// NewEntityLog 建空日志。
func NewEntityLog() *EntityLog {
	return &EntityLog{seq: NewEntitySeq(), byEnt: map[string][]int{}}
}

// Sequencer 暴露底层发号器（需要跨存储水位时可复用）。
func (l *EntityLog) Sequencer() *EntitySeq { return l.seq }

// Append 追加一条事务行并为其分配实体内部序号，返回带 Seq 的副本。
// 入参 r 的 Seq 会被覆盖；EntityType/OrderID 共同划定序号域。
func (l *EntityLog) Append(r AuditRow) (AuditRow, error) {
	if r.EntityType == "" || r.OrderID == "" {
		return AuditRow{}, model.ErrBadRequest
	}
	seq, err := l.seq.Next(r.EntityType, r.OrderID)
	if err != nil {
		return AuditRow{}, err
	}
	r.Seq = seq

	l.mu.Lock()
	l.rows = append(l.rows, r)
	idx := len(l.rows) - 1
	domain := seqDomain(r.EntityType, r.OrderID)
	l.byEnt[domain] = append(l.byEnt[domain], idx)
	l.mu.Unlock()
	return r, nil
}

// Len 返回已追加行数。
func (l *EntityLog) Len() int {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return len(l.rows)
}

// Rows 返回全部行的副本（按追加顺序）。
func (l *EntityLog) Rows() []AuditRow {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]AuditRow, len(l.rows))
	copy(out, l.rows)
	return out
}

// Trace 返回某实体链上的事务，按 Seq 升序（回溯的统一入口）。
// 未登记实体返回空切片。
func (l *EntityLog) Trace(entityType, entityID string) []AuditRow {
	l.mu.RLock()
	idxs := append([]int(nil), l.byEnt[seqDomain(entityType, entityID)]...)
	l.mu.RUnlock()
	out := make([]AuditRow, 0, len(idxs))
	l.mu.RLock()
	for _, i := range idxs {
		out = append(out, l.rows[i])
	}
	l.mu.RUnlock()
	SortBySeq(out)
	return out
}

// SortBySeq 按实体序号升序稳定排序。
func SortBySeq(rs []AuditRow) {
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].Seq < rs[j].Seq })
}

// SortAll 按统一排序键 (entity_type, order_id, seq) 排序全量行，
// 导出/对账时使用。
func SortAll(rs []AuditRow) {
	sort.SliceStable(rs, func(i, j int) bool {
		a, b := rs[i], rs[j]
		if a.EntityType != b.EntityType {
			return a.EntityType < b.EntityType
		}
		if a.OrderID != b.OrderID {
			return a.OrderID < b.OrderID
		}
		return a.Seq < b.Seq
	})
}

// ChainOrderOK 报告一条链的序号是否从 1 开始、严格递增且无重复
// （允许有洞：序号差 >1 不算错，丢事件不破坏定序）。
func ChainOrderOK(chain []AuditRow) bool {
	seen := map[int64]bool{}
	var prev int64 = 0
	for _, r := range chain {
		if r.Seq <= prev || seen[r.Seq] {
			return false
		}
		seen[r.Seq] = true
		prev = r.Seq
	}
	return true
}

// ChainCount 返回日志中出现过的实体链数量。
func (l *EntityLog) ChainCount() int {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return len(l.byEnt)
}
