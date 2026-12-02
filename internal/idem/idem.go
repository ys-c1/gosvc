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
	mu  sync.Mutex
	m   map[string]entry
}

// New 建表。
func New(ttl time.Duration) *Store {
	return &Store{ttl: ttl, m: map[string]entry{}}
}

// Len 返回当前有效条目数。
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gc()
	return len(s.m)
}

func (s *Store) gc() {
	now := time.Now()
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
	// 只缓存已形成业务结果的响应（码 < 400）。4xx/5xx 表示请求被拒绝或执行中断，
	// 不是可复用的幂等结果：若把 500/429 也按 key 缓存，调用方用同键重试时
	// 只会命中旧错误、不会重新执行，瞬时故障被放大成“重试必败”。
	if resp.Code < 400 {
		s.mu.Lock()
		s.m[key] = entry{resp: resp, at: time.Now()}
		s.mu.Unlock()
	}
	return resp, false
}
