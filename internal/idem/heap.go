// 时间堆（min-heap by 到期时间）+ map 的幂等表：换数据结构后的对照实现。
//
// 与分片+周期扫描的本质区别：
//   - 过期顺序由堆顶直接给出，每次读写只弹出"确已过期"的堆顶，
//     每个条目至多入堆、出堆各一次，清理总成本 O(K log K) 摊到 K 次写，
//     单次操作的过期处理摊还 O(log K)、且与表大小无关地有界；
//   - 不存在"分片数 × 扫描周期"的二维调参，也就没有可行域为空的问题；
//   - 单条惰性仍然保留：读到过期键就地删除并标记堆槽。
package idem

import (
	"container/heap"
	"sync"
	"sync/atomic"
	"time"

	"gosvc/internal/model"
)

// heapItem 是堆里的一个槽位。键被覆盖/惰性删除时 slot.dead 置 true，
// 堆顶弹出时跳过死槽，避免在 map 侧做 O(n) 的 heap.Remove。
type heapItem struct {
	key  string
	at   int64 // 写入纳秒时间戳
	resp *model.Resp
	dead bool
}

type expiryHeap []*heapItem

func (h expiryHeap) Len() int            { return len(h) }
func (h expiryHeap) Less(i, j int) bool  { return h[i].at < h[j].at }
func (h expiryHeap) Swap(i, j int)       { h[i], h[j] = h[j], h[i] }
func (h *expiryHeap) Push(x interface{}) { *h = append(*h, x.(*heapItem)) }
func (h *expiryHeap) Pop() interface{} {
	old := *h
	n := len(old)
	it := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return it
}

// HeapStore 用时间堆管理过期，无扫描参数。
type HeapStore struct {
	ttlNS int64
	clock *Clock
	mu    sync.Mutex
	m     map[string]*heapItem
	h     expiryHeap

	evicts atomic.Int64 // 累计弹出的过期条目数（含死槽）
}

// NewHeap 建时间堆表。
func NewHeap(ttl time.Duration) *HeapStore {
	return NewHeapWithClock(ttl, NewRealClock())
}

// NewHeapWithClock 用指定时钟建表（测试与压测入口）。
func NewHeapWithClock(ttl time.Duration, clock *Clock) *HeapStore {
	hs := &HeapStore{
		ttlNS: int64(ttl),
		clock: clock,
		m:     map[string]*heapItem{},
		h:     expiryHeap{},
	}
	heap.Init(&hs.h)
	return hs
}

// Evicts 返回累计过期弹出次数。
func (s *HeapStore) Evicts() int64 { return s.evicts.Load() }

// evict 弹出所有已到期的堆顶；死槽一并跳过。调用方须持锁。
func (s *HeapStore) evict() {
	now := s.clock.NowNS()
	for s.h.Len() > 0 {
		top := s.h[0]
		if now-top.at <= s.ttlNS {
			return // 堆顶都没过期，其余更年轻
		}
		heap.Pop(&s.h)
		s.evicts.Add(1)
		if top.dead {
			continue
		}
		// 只有 map 仍指向这个槽位时才删 map，防止误删覆盖后的新槽。
		if cur, ok := s.m[top.key]; ok && cur == top {
			delete(s.m, top.key)
		}
	}
}

// Len 返回当前有效条目数。
func (s *HeapStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evict()
	return len(s.m)
}

// Put 直接写入/覆盖一个键（不经过命中判断），用于覆盖语义与压测预填。
func (s *HeapStore) Put(key string, resp *model.Resp) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.m[key]; ok {
		old.dead = true // 旧槽留给堆顶弹出
	}
	item := &heapItem{key: key, at: s.clock.NowNS(), resp: resp}
	s.m[key] = item
	heap.Push(&s.h, item)
}

// Do 同键只执行一次。第二个返回值表示是否命中缓存。
func (s *HeapStore) Do(key string, fn func() *model.Resp) (*model.Resp, bool) {
	s.mu.Lock()
	s.evict()
	if slot, ok := s.m[key]; ok {
		now := s.clock.NowNS()
		if now-slot.at <= s.ttlNS {
			cp := *slot.resp
			s.mu.Unlock()
			cp.Body = append([]byte(nil), cp.Body...)
			return &cp, true
		}
		// 惰性删除：标记旧槽，堆顶到点再弹出。
		slot.dead = true
		delete(s.m, key)
	}
	s.mu.Unlock()

	resp := fn()
	if resp == nil {
		return &model.Resp{Code: 500}, false
	}
	s.mu.Lock()
	item := &heapItem{key: key, at: s.clock.NowNS(), resp: resp}
	s.m[key] = item
	heap.Push(&s.h, item)
	s.mu.Unlock()
	return resp, false
}
