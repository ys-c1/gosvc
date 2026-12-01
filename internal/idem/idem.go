// Package idem 提供幂等键存储：同键只执行一次，命中复用首次响应。
package idem

import (
	"sync"
	"time"

	"gosvc/internal/model"
)

type entry struct {
	resp *model.Resp
	at   time.Time
}

// Store 是带 TTL 的幂等表。
type Store struct {
	ttl time.Duration
	now func() time.Time
	mu  sync.Mutex
	m   map[string]entry
}

// New 建表。
func New(ttl time.Duration) *Store {
	return &Store{ttl: ttl, now: time.Now, m: map[string]entry{}}
}

// SetClock 替换时间源，供对账仿真与测试注入。
func (s *Store) SetClock(now func() time.Time) {
	s.mu.Lock()
	s.now = now
	s.mu.Unlock()
}

// TTL 返回键的存活时间。
func (s *Store) TTL() time.Duration { return s.ttl }

// Len 返回当前有效条目数。
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gc()
	return len(s.m)
}

func (s *Store) gc() {
	now := s.now()
	for k, v := range s.m {
		if now.Sub(v.at) > s.ttl {
			delete(s.m, k)
		}
	}
}

// Do 同键只执行一次。第二个返回值表示是否命中缓存。
func (s *Store) Do(key string, fn func() *model.Resp) (*model.Resp, bool) {
	s.mu.Lock()
	s.gc()
	if e, ok := s.m[key]; ok {
		s.mu.Unlock()
		cp := *e.resp
		cp.Body = append([]byte(nil), e.resp.Body...)
		return &cp, true
	}
	s.mu.Unlock()

	resp := fn()
	if resp == nil {
		return &model.Resp{Code: 500}, false
	}
	s.mu.Lock()
	s.m[key] = entry{resp: resp, at: s.now()}
	s.mu.Unlock()
	return resp, false
}

// Lookup 供对账追溯：按幂等键查当时的响应。
// 键已过期则查不到，因此可追溯等价于 TTL 不短于对账周期。
func (s *Store) Lookup(key string) (*model.Resp, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gc()
	e, ok := s.m[key]
	if !ok {
		return nil, false
	}
	cp := *e.resp
	cp.Body = append([]byte(nil), e.resp.Body...)
	return &cp, true
}

// TTLRange 求可追溯且不超内存预算的存活时间区间 [lo, hi]。
// lo 是对账周期：键必须活到下一次对账，否则对账时必然查不到。
// hi 由内存预算、键到达速率与单键占用决定：memBytes/(ratePerSec*keyBytes) 秒。
// 两个界方向相反：对账周期把 lo 往右推，内存预算把 hi 往左压。
// ok 为假表示区间为空，需缩短对账周期、降低键速率或加大内存预算。
func TTLRange(period time.Duration, ratePerSec, keyBytes, memBytes float64) (lo, hi time.Duration, ok bool) {
	lo = period
	if ratePerSec <= 0 || keyBytes <= 0 || memBytes <= 0 {
		return lo, 0, false
	}
	hi = time.Duration(memBytes / (ratePerSec * keyBytes) * float64(time.Second))
	return lo, hi, lo <= hi
}
