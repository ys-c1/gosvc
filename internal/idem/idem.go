// Package idem 提供幂等键存储：同键只执行一次，命中复用首次响应。
package idem

import (
	"sync"
	"time"

	"gosvc/internal/model"
)

type entry struct {
	resp *model.Resp
	at   int64 // 写入时的纳秒时间戳
}

// Store 是带 TTL 的幂等表。
type Store struct {
	ttl   time.Duration
	clock *Clock
	mu    sync.Mutex
	m     map[string]entry
}

// New 建表。
func New(ttl time.Duration) *Store {
	return NewWithClock(ttl, NewRealClock())
}

// NewWithClock 用指定时钟建表（测试与压测入口）。
func NewWithClock(ttl time.Duration, clock *Clock) *Store {
	return &Store{ttl: ttl, clock: clock, m: map[string]entry{}}
}

// Len 返回当前有效条目数。
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gc()
	return len(s.m)
}

func (s *Store) gc() {
	now := s.clock.NowNS()
	for k, v := range s.m {
		if now-v.at > s.ttlNS() {
			delete(s.m, k)
		}
	}
}

func (s *Store) ttlNS() int64 { return int64(s.ttl) }

// Put 直接写入一个键，用于预填（基线表语义上等同无条件覆盖）。
func (s *Store) Put(key string, resp *model.Resp) {
	s.mu.Lock()
	s.m[key] = entry{resp: resp, at: s.clock.NowNS()}
	s.mu.Unlock()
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
	s.m[key] = entry{resp: resp, at: s.clock.NowNS()}
	s.mu.Unlock()
	return resp, false
}
