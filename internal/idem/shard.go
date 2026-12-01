// 分片 + 惰性过期的幂等表。
//
// 设计要点（对照 idem.go 的单 map 全表 gc）：
//   - 键按 FNV 哈希散到 N 个桶，每桶一把锁，扫描只遍历单个桶；
//   - 每个桶记上次扫描时间 lastScan，两次扫描间隔超过 scanEvery 才真正遍历，
//     扫描成本被摊到触发它的那一次读写上（惰性，无后台 goroutine）；
//   - 单条惰性：读到/写到已过期的键时就地删除，保证两次扫描之间也不会
//     返回过期响应。
package idem

import (
	"hash/fnv"
	"sync"
	"sync/atomic"
	"time"

	"gosvc/internal/model"
)

// Clock 是可注入的时钟：生产用 wall clock，测试/压测用虚拟时钟。
// 纳秒精度的原子计数，零值不可用，请用 NewRealClock 或 NewVirtualClock 构造。
type Clock struct {
	ns atomic.Int64
}

// NewRealClock 以当前 wall time 为起点建时钟。
func NewRealClock() *Clock {
	c := &Clock{}
	c.ns.Store(time.Now().UnixNano())
	return c
}

// NewVirtualClock 以给定纳秒时间戳为起点建虚拟时钟。
func NewVirtualClock(startNS int64) *Clock {
	c := &Clock{}
	c.ns.Store(startNS)
	return c
}

// Now 返回当前时间。
func (c *Clock) Now() time.Time { return time.Unix(0, c.ns.Load()) }

// NowNS 返回当前纳秒时间戳。
func (c *Clock) NowNS() int64 { return c.ns.Load() }

// Set 把时钟拨到指定纳秒时间戳（仅虚拟时钟场景使用）。
func (c *Clock) Set(ns int64) { c.ns.Store(ns) }

// Add 把时钟向前推 d。
func (c *Clock) Add(d time.Duration) { c.ns.Add(int64(d)) }

type shard struct {
	mu       sync.Mutex
	m        map[string]entry
	lastScan int64 // 纳秒时间戳
}

// ShardStore 是按桶分片、惰性过期的幂等表。
type ShardStore struct {
	ttlNS    int64
	scanNS   int64
	clock    *Clock
	shards   []*shard
	mask     uint32
	shardCnt int

	// 观测计数（原子），压测时用来核对扫描被摊薄的程度。
	scans     atomic.Int64
	scanSteps atomic.Int64 // 历次扫描累计遍历的条目数
}

// nextPow2 返回不小于 n 的最小 2 的幂。
func nextPow2(n int) int {
	p := 1
	for p < n {
		p <<= 1
	}
	return p
}

// NewShard 建分片表。shardN 会向上取整到 2 的幂以便用掩码取模；
// scanEvery 是单桶两次全桶扫描的最小间隔。
func NewShard(ttl, scanEvery time.Duration, shardN int) *ShardStore {
	return NewShardWithClock(ttl, scanEvery, shardN, NewRealClock())
}

// NewShardWithClock 用指定时钟建分片表（测试与压测入口）。
func NewShardWithClock(ttl, scanEvery time.Duration, shardN int, clock *Clock) *ShardStore {
	n := nextPow2(shardN)
	ss := &ShardStore{
		ttlNS:    int64(ttl),
		scanNS:   int64(scanEvery),
		clock:    clock,
		shards:   make([]*shard, n),
		mask:     uint32(n - 1),
		shardCnt: n,
	}
	for i := range ss.shards {
		ss.shards[i] = &shard{m: map[string]entry{}, lastScan: clock.NowNS()}
	}
	return ss
}

// ShardCount 返回实际分片数（入参向上取整到 2 的幂后的值）。
func (s *ShardStore) ShardCount() int { return s.shardCnt }

// Scans 返回累计触发的桶扫描次数。
func (s *ShardStore) Scans() int64 { return s.scans.Load() }

// ScanSteps 返回历次扫描累计遍历的条目数。
func (s *ShardStore) ScanSteps() int64 { return s.scanSteps.Load() }

func (s *ShardStore) bucket(key string) *shard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return s.shards[h.Sum32()&s.mask]
}

// maybeScan 惰性扫描：距上次扫描超过 scanNS 才遍历本桶清理过期键。
// 调用方须持有 b.mu。
func (s *ShardStore) maybeScan(b *shard) {
	now := s.clock.NowNS()
	if now-b.lastScan < s.scanNS {
		return
	}
	b.lastScan = now
	s.scans.Add(1)
	steps := 0
	for k, v := range b.m {
		steps++
		if now-v.at > s.ttlNS {
			delete(b.m, k)
		}
	}
	s.scanSteps.Add(int64(steps))
}

// Len 返回当前有效条目数（会对每个桶触发一次到期扫描）。
func (s *ShardStore) Len() int {
	total := 0
	now := s.clock.NowNS()
	for _, b := range s.shards {
		b.mu.Lock()
		s.maybeScan(b)
		for k, v := range b.m {
			if now-v.at > s.ttlNS {
				delete(b.m, k)
			}
		}
		total += len(b.m)
		b.mu.Unlock()
	}
	return total
}

// Put 直接写入/覆盖一个键，用于预填。
func (s *ShardStore) Put(key string, resp *model.Resp) {
	b := s.bucket(key)
	b.mu.Lock()
	b.m[key] = entry{resp: resp, at: s.clock.NowNS()}
	b.mu.Unlock()
}

// Do 同键只执行一次。第二个返回值表示是否命中缓存。
func (s *ShardStore) Do(key string, fn func() *model.Resp) (*model.Resp, bool) {
	b := s.bucket(key)
	now := s.clock.NowNS()

	b.mu.Lock()
	s.maybeScan(b)
	if e, ok := b.m[key]; ok {
		if now-e.at > s.ttlNS {
			// 单条惰性过期：扫描间隔内到期的键就地清理。
			delete(b.m, key)
		} else {
			b.mu.Unlock()
			cp := *e.resp
			cp.Body = append([]byte(nil), e.resp.Body...)
			return &cp, true
		}
	}
	b.mu.Unlock()

	resp := fn()
	if resp == nil {
		return &model.Resp{Code: 500}, false
	}
	b.mu.Lock()
	b.m[key] = entry{resp: resp, at: s.clock.NowNS()}
	b.mu.Unlock()
	return resp, false
}
