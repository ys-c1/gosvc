package cacheorder

import (
	"container/heap"
	"math/rand"
)

// OpKind 标识一类存储操作，用于延迟采样。
type OpKind int

const (
	OpCacheGet OpKind = iota
	OpCacheSet
	OpCacheDel
	OpDBRead
	OpDBWrite
)

// Entry 是缓存中的一个条目。Value 与 Version 一起写入；
// Expiry 是绝对虚拟时刻，Expiry <= now 视为已过期（等同于缺失）。
type Entry struct {
	Version int64  `json:"version"`
	Value   string `json:"value"`
	Expiry  int64  `json:"expiry_ms"`
}

// event 是事件堆节点；同刻按 seq FIFO，保证调度确定。
type event struct {
	t   int64
	seq uint64
	fn  func()
	idx int
}

type eventHeap []*event

func (h eventHeap) Len() int { return len(h) }
func (h eventHeap) Less(i, j int) bool {
	if h[i].t != h[j].t {
		return h[i].t < h[j].t
	}
	return h[i].seq < h[j].seq
}
func (h eventHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].idx = i
	h[j].idx = j
}
func (h *eventHeap) Push(x any) {
	e := x.(*event)
	e.idx = len(*h)
	*h = append(*h, e)
}
func (h *eventHeap) Pop() any {
	old := *h
	n := len(old)
	e := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return e
}

// Stats 是引擎内部的操作计数。
type Stats struct {
	CacheGet    int64
	CacheSet    int64
	CacheDel    int64
	DBRead      int64
	DBWrite     int64
	CacheOpFail int64 // 缓存变更尝试失败次数（含重试）
}

// Engine 是单线程离散事件引擎。所有状态只在事件回调中变更，
// 因此“交织”由事件顺序真实产生，而不是用公式假装竞争。
type Engine struct {
	now   int64
	q     eventHeap
	seq   uint64
	rng   *rand.Rand
	lat   func(OpKind) int64
	failP float64

	db    DBState
	cache map[string]*Entry

	stats Stats

	// hint 是最近一次状态变更给出的成因提示，台账在开片段时消费。
	hint string

	// observe 在每个事件回调执行后调用，用于台账观测。
	observe func(now int64)

	// 全局串行化闸门（cfg.SerializeAll）：同一时刻只允许一个读周期/写协议在飞。
	gateHeld  bool
	gateWait  []func()
	serialize bool
}

// DBState 是数据库的最新已提交状态（模型为单键线性可化）。
type DBState struct {
	Version int64
	Value   string
}

// NewEngine 创建引擎并预置种子状态：DB=v0，缓存=v0 且带完整 TTL。
func NewEngine(seed int64, failP float64, prof LatencyProfile) *Engine {
	r := rand.New(rand.NewSource(seed))
	e := &Engine{
		rng:   r,
		failP: failP,
		cache: make(map[string]*Entry),
	}
	e.lat = func(k OpKind) int64 { return prof.Duration(k, r) }
	heap.Init(&e.q)
	e.SeedState(Key, 0, "v0", TTLMS)
	return e
}

// SeedState 预置 DB 与缓存一致的初始状态。
func (e *Engine) SeedState(key string, ver int64, val string, ttl int64) {
	e.db = DBState{Version: ver, Value: val}
	e.cache[key] = &Entry{Version: ver, Value: val, Expiry: ttl} // now=0
}

// Now 返回当前虚拟时间（ms）。
func (e *Engine) Now() int64 { return e.now }

// RNG 暴露给编排层采样思考时间/启动抖动（同一条确定性随机流）。
func (e *Engine) RNG() *rand.Rand { return e.rng }

// StatsSnapshot 返回操作计数。
func (e *Engine) StatsSnapshot() Stats { return e.stats }

// SetHint 设置成因标签。
func (e *Engine) SetHint(h string) { e.hint = h }

// Hint 读取并清除成因标签。
func (e *Engine) ConsumeHint() string {
	h := e.hint
	e.hint = ""
	return h
}

func (e *Engine) scheduleAt(t int64, fn func()) {
	e.seq++
	heap.Push(&e.q, &event{t: t, seq: e.seq, fn: fn})
}

// At 在绝对虚拟时刻 t 调度。
func (e *Engine) At(t int64, fn func()) { e.scheduleAt(t, fn) }

// After 在当前时刻之后 d ms 调度。
func (e *Engine) After(d int64, fn func()) { e.scheduleAt(e.now+d, fn) }

// RunUntil 排空所有 t<=end 的事件。
func (e *Engine) RunUntil(end int64) {
	for e.q.Len() > 0 {
		ev := heap.Pop(&e.q).(*event)
		if ev.t > end {
			// 超出观测窗的定时器直接丢弃（各 actor 也会在窗内自行停止）。
			return
		}
		e.now = ev.t
		ev.fn()
		if e.observe != nil {
			e.observe(e.now)
		}
	}
}

// GateAcquire 请求全局串行化闸门。关闭时立即执行；
// 开启时若闸门被占则排队，Release 时按 FIFO 在同一时刻授予。
func (e *Engine) GateAcquire(fn func()) {
	if !e.gateEnabled() {
		fn()
		return
	}
	if !e.gateHeld {
		e.gateHeld = true
		fn()
		return
	}
	e.gateWait = append(e.gateWait, fn)
}

func (e *Engine) gateEnabled() bool { return e.serialize }

// EnableSerialization 打开全局读写串行化闸门。
func (e *Engine) EnableSerialization() {
	e.serialize = true
	e.gateWait = nil
}

// GateRelease 释放闸门并把下一个等待者以同刻事件方式授予（保持事件循环纪律）。
func (e *Engine) GateRelease() {
	if !e.serialize {
		return
	}
	e.gateHeld = false
	if len(e.gateWait) > 0 {
		next := e.gateWait[0]
		e.gateWait = e.gateWait[1:]
		e.gateHeld = true
		e.scheduleAt(e.now, next)
	}
}

// Divergence 报告键在当前时刻是否“缓存存在且未过期但版本落后于库最新提交”。
// 缓存缺失/过期不算不一致（缓存本来就可以没有）。
func (e *Engine) Divergence(key string) (cacheVer, dbVer int64, active bool) {
	dbVer = e.db.Version
	ent, ok := e.cache[key]
	if !ok || ent.Expiry <= e.now {
		return 0, dbVer, false
	}
	if ent.Version != e.db.Version {
		return ent.Version, dbVer, true
	}
	return ent.Version, dbVer, false
}

// RepairBackfill 是对账器的可靠修复动作：用库最新值立即回填缓存并刷新 TTL。
func (e *Engine) RepairBackfill(key string, ttl int64) {
	e.cache[key] = &Entry{Version: e.db.Version, Value: e.db.Value, Expiry: e.now + ttl}
}

// CacheGet 模拟缓存读 RPC：结果在“派发时刻”快照（模拟读请求到达缓存时的状态），
// 耗时 d 后把快照交回调用方。命中返回条目指针与 true；过期按未命中处理。
func (e *Engine) CacheGet(key string, cb func(ent *Entry, hit bool)) {
	now := e.now
	ent, hit := e.cacheSnapshotAt(key, now)
	d := e.lat(OpCacheGet)
	e.stats.CacheGet++
	e.After(d, func() { cb(ent, hit) })
}

func (e *Engine) cacheSnapshotAt(key string, now int64) (*Entry, bool) {
	ent, ok := e.cache[key]
	if !ok || ent.Expiry <= now {
		return nil, false
	}
	return ent, true
}

// CacheSet 模拟缓存写 RPC：耗时结束时原子生效；以 failP 概率整体失败且不生效。
func (e *Engine) CacheSet(key string, ver int64, val string, ttl int64, cb func(ok bool)) {
	d := e.lat(OpCacheSet)
	e.stats.CacheSet++
	e.After(d, func() {
		if e.rng.Float64() < e.failP {
			e.stats.CacheOpFail++
			e.hint = CauseOpFailure
			cb(false)
			return
		}
		e.cache[key] = &Entry{Version: ver, Value: val, Expiry: e.now + ttl}
		if ver < e.db.Version {
			e.hint = CauseStaleFill // 旧快照回填，覆盖/制造落后缓存
		} else {
			e.hint = "write_backfill"
		}
		cb(true)
	})
}

// CacheDel 模拟缓存删除 RPC：完成时删除键；失败则状态不变并回调 false。
func (e *Engine) CacheDel(key string, cb func(ok bool)) {
	d := e.lat(OpCacheDel)
	e.stats.CacheDel++
	e.After(d, func() {
		if e.rng.Float64() < e.failP {
			e.stats.CacheOpFail++
			e.hint = CauseOpFailure
			cb(false)
			return
		}
		delete(e.cache, key)
		e.hint = "cache_delete"
		cb(true)
	})
}

// DBRead 模拟数据库读：在调用时刻取 MVCC 快照（版本/值），耗时后返回快照。
// 这使得“读在写提交前取到旧值、响应/回填落在提交后”的经典交织可真实发生。
func (e *Engine) DBRead(key string, cb func(ver int64, val string)) {
	ver, val := e.db.Version, e.db.Value
	d := e.lat(OpDBRead)
	e.stats.DBRead++
	e.After(d, func() { cb(ver, val) })
}

// DBWrite 模拟数据库写：耗时结束时提交（版本前进）。实验中库不注入失败，
// 因为双写争论的焦点是缓存侧步骤；库失败属于另一类问题。
func (e *Engine) DBWrite(key string, ver int64, val string, cb func()) {
	d := e.lat(OpDBWrite)
	e.stats.DBWrite++
	e.After(d, func() {
		e.db.Version = ver
		e.db.Value = val
		e.hint = CauseOrderGap // 库已提交，缓存侧动作尚未完成
		cb()
	})
}
