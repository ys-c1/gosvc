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

// call 表示一次正在进行中的同键计算。等待者通过 done 收到结果，
// 不会各自再执行一次 fn。
type call struct {
	done chan struct{}
	resp *model.Resp
}

// Store 是带 TTL 的幂等表。
//
// 不变式：对同一个 key，fn 最多执行一次（在 TTL 窗口内）。
// 旧实现把“查缓存”放在锁内、把“执行 fn + 回写”放在锁外，
// 两个并发请求会同时判定未命中并各执行一次 fn；本实现用 inflight
// 表把“查询-执行-回写”合并为一个原子操作。
type Store struct {
	ttl      time.Duration
	mu       sync.Mutex
	m        map[string]entry
	inflight map[string]*call
}

// New 建表。
func New(ttl time.Duration) *Store {
	return &Store{ttl: ttl, m: map[string]entry{}, inflight: map[string]*call{}}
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

// Do 同键只执行一次。第二个返回值表示是否命中已有结果
// （缓存命中，或加入了另一个正在进行中的同键请求）。
//
// 并发语义与唯一索引一致：第一个请求负责执行 fn，其余同键请求等待并复用
// 它的响应，相当于数据库里唯一约束冲突后的“读取已存在记录”。
func (s *Store) Do(key string, fn func() *model.Resp) (*model.Resp, bool) {
	s.mu.Lock()
	s.gc()
	if e, ok := s.m[key]; ok {
		s.mu.Unlock()
		return cloneResp(e.resp), true
	}
	if c, ok := s.inflight[key]; ok {
		s.mu.Unlock()
		<-c.done
		return cloneResp(c.resp), true
	}
	c := &call{done: make(chan struct{})}
	s.inflight[key] = c
	s.mu.Unlock()

	resp := s.exec(key, c, fn)
	return cloneResp(resp), false
}

func (s *Store) exec(key string, c *call, fn func() *model.Resp) (resp *model.Resp) {
	defer func() {
		if r := recover(); r != nil {
			s.fail(key, c)
			panic(r)
		}
		s.finish(key, c, resp)
	}()
	resp = fn()
	if resp == nil {
		resp = &model.Resp{Code: 500}
	}
	return resp
}

// finish 发布结果并唤醒等待者。结果与缓存各存一份副本，
// 避免调用方修改响应体后污染缓存。
func (s *Store) finish(key string, c *call, resp *model.Resp) {
	stored := cloneResp(resp)
	s.mu.Lock()
	s.m[key] = entry{resp: stored, at: time.Now()}
	delete(s.inflight, key)
	s.mu.Unlock()
	c.resp = cloneResp(resp)
	close(c.done)
}

// fail 在 fn panic 时不污染缓存，只让等待者拿到 500 并解除阻塞。
func (s *Store) fail(key string, c *call) {
	s.mu.Lock()
	delete(s.inflight, key)
	s.mu.Unlock()
	c.resp = &model.Resp{Code: 500}
	close(c.done)
}

func cloneResp(r *model.Resp) *model.Resp {
	if r == nil {
		return &model.Resp{Code: 500}
	}
	cp := *r
	cp.Body = append([]byte(nil), r.Body...)
	return &cp
}
