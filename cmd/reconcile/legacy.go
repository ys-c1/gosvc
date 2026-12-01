package main

import (
	"sync"
	"time"

	"gosvc/internal/model"
)

// idemRunner 是对账实验中可互换的幂等执行器：修复后的三态 Store
// 与两个缺陷基线都实现它。
type idemRunner interface {
	Do(key string, fn func() *model.Resp) (*model.Resp, bool)
}

// legacyTwoState 复现任务描述的缺陷形态（缺陷 B：占位被当成有结果读走）。
//
// 表行在业务执行“之前”就插入了占位，但代码只写了两种读法：
//   - 键存在 → 直接把行里的 resp 当作首次结果返回（还报 hit=true）；
//   - 键不存在 → 执行 fn。
//
// 占位行里放的是零值空响应（Code=0、Body=nil）。于是并发的第二个及
// 之后的请求在 owner 业务完成前读到占位行，拿到空响应；而业务本身
// 只由 owner 执行一遍——从调用方视角看就是“业务只执行了一半/结果丢失”。
// 过期只有一种处理：按同一个 TTL 直接删除行，没有独立的占位超时语义。
type legacyTwoState struct {
	ttl time.Duration
	mu  sync.Mutex
	m   map[string]*legacyEntry
}

type legacyEntry struct {
	resp *model.Resp
	at   time.Time
}

func newLegacyTwoState(ttl time.Duration) *legacyTwoState {
	return &legacyTwoState{ttl: ttl, m: map[string]*legacyEntry{}}
}

func (l *legacyTwoState) Do(key string, fn func() *model.Resp) (*model.Resp, bool) {
	l.mu.Lock()
	now := time.Now()
	for k, e := range l.m {
		if now.Sub(e.at) > l.ttl {
			delete(l.m, k)
		}
	}
	if e, ok := l.m[key]; ok {
		// 缺陷点：不区分占位与有结果，直接拷贝 e.resp。
		cp := *e.resp
		cp.Body = append([]byte(nil), e.resp.Body...)
		l.mu.Unlock()
		return &cp, true
	}
	// 先落“占位”，但它在状态维度上没有独立身份，只是一条空结果行。
	l.m[key] = &legacyEntry{resp: &model.Resp{Code: 0}, at: time.Now()}
	l.mu.Unlock()

	resp := fn()
	if resp == nil {
		return &model.Resp{Code: 500}, false
	}
	l.mu.Lock()
	l.m[key] = &legacyEntry{resp: resp, at: time.Now()}
	l.mu.Unlock()
	return resp, false
}

// skeletonCheckAct 逐行复刻修复前提交 4f9c980 中 idem.Store.Do 的算法
// （缺陷 A：连占位行都没有）：锁内只做 map 查，未命中就解锁，
// 在锁外执行 fn，完成后才加锁写回。并发请求全部看到“不存在”，
// 因而每个请求都执行一遍业务（重复执行），但不会产生空响应。
type skeletonCheckAct struct {
	ttl time.Duration
	mu  sync.Mutex
	m   map[string]skeletonEntry
}

type skeletonEntry struct {
	resp *model.Resp
	at   time.Time
}

func newSkeletonCheckAct(ttl time.Duration) *skeletonCheckAct {
	return &skeletonCheckAct{ttl: ttl, m: map[string]skeletonEntry{}}
}

func (s *skeletonCheckAct) Do(key string, fn func() *model.Resp) (*model.Resp, bool) {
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
	s.m[key] = skeletonEntry{resp: resp, at: time.Now()}
	s.mu.Unlock()
	return resp, false
}

func (s *skeletonCheckAct) gc() {
	now := time.Now()
	for k, v := range s.m {
		if now.Sub(v.at) > s.ttl {
			delete(s.m, k)
		}
	}
}

// TaggedReq 是一条带实验坐标的响应记录。
type TaggedReq struct {
	Impl       string `json:"impl"`
	Level      int    `json:"concurrency"`
	Round      int    `json:"round"`
	Index      int    `json:"index"`
	Code       int    `json:"code"`
	BodyLen    int    `json:"body_len"`
	Body       string `json:"body,omitempty"`
	HitCache   bool   `json:"hit_cache"`
	Empty      bool   `json:"empty_response"`
	EmptyState string `json:"empty_read_state,omitempty"` // 空响应被读成的状态归因
}

// classify 把一次 Do 的返回归类。
func classify(impl string, level, round, idx int, r *model.Resp, hit bool) TaggedReq {
	t := TaggedReq{Impl: impl, Level: level, Round: round, Index: idx, HitCache: hit}
	if r == nil {
		t.Code = 0
		t.Empty = true
		t.EmptyState = "nil"
		return t
	}
	t.Code = r.Code
	t.BodyLen = len(r.Body)
	if len(r.Body) > 0 {
		t.Body = string(r.Body)
	}
	t.Empty = len(r.Body) == 0
	if t.Empty && impl == implLegacy {
		// 缺陷 B 的空响应来自占位行被两态读路径当作“有结果”。
		t.EmptyState = "pending(占位) 被误读为 done(有结果)"
	}
	return t
}
