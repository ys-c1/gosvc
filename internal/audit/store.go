package audit

import (
	"context"
	"sync"
	"time"
)

// Store 是审计热存（在线读模型）：进程内追加式索引，
// 对应生产环境中位于只读副本上的 audit_events 热表。
// 写路径（Recorder/Sink/Manager）持有 *Store；查询路径只拿 Reader 接口。
type Store struct {
	mu      sync.RWMutex
	records []Record
}

// NewStore 建空热存。
func NewStore() *Store {
	return &Store{}
}

// Append 写入一条记录；ID 或时间为空时补齐。
func (s *Store) Append(r Record) Record {
	if r.ID == "" {
		r.ID = NewID()
	}
	if r.Time.IsZero() {
		r.Time = time.Now().UTC()
	} else {
		r.Time = r.Time.UTC()
	}
	r.Extra = cloneStringMap(r.Extra)
	s.mu.Lock()
	s.records = append(s.records, r)
	s.mu.Unlock()
	return r
}

// EventSink 返回一个适配旧 Recorder 的 Sink：把 Event 按指定分级落入热存。
// 典型用法：audit.New(hot.EventSink(audit.KindSecurity))。
func (s *Store) EventSink(k Kind) Sink {
	return func(e Event) error {
		kind := e.Kind
		if kind == "" {
			kind = k
		}
		s.Append(NewRecord(kind, e, time.Time{}))
		return nil
	}
}

// Len 返回热存记录数。
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.records)
}

// QueryAudit 实现 Reader：按条件过滤，返回命中记录（未排序，由 QueryService 归并排序）。
func (s *Store) QueryAudit(_ context.Context, q Query) ([]Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Record, 0)
	for _, r := range s.records {
		if matchRecord(r, q) {
			out = append(out, r)
		}
	}
	return out, nil
}

// DrainMovable 取出并移除所有“超过该类型 HotTTL”的记录，供冷存迁移。
// ttlFor 由策略集提供，支持按类型不同的热存窗口。
func (s *Store) DrainMovable(now time.Time, ttlFor func(Kind) time.Duration) []Record {
	now = now.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	moved := make([]Record, 0)
	kept := s.records[:0]
	for _, r := range s.records {
		ttl := ttlFor(r.Kind)
		if ttl > 0 && now.Sub(r.Time) > ttl {
			moved = append(moved, r)
			continue
		}
		kept = append(kept, r)
	}
	s.records = kept
	return moved
}

// Remove 按 ID 删除记录，返回实际删除数。
func (s *Store) Remove(ids map[string]struct{}) int {
	if len(ids) == 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.records[:0]
	removed := 0
	for _, r := range s.records {
		if _, ok := ids[r.ID]; ok {
			removed++
			continue
		}
		kept = append(kept, r)
	}
	s.records = kept
	return removed
}
