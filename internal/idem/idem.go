// Package idem 提供幂等键存储：同键只执行一次，命中复用首次响应。
//
// 键的生命周期是显式三态（外加“空”）：
//
//	空(absent) ──原子认领──▶ 占位(pending) ──业务成功──▶ 有结果(done)
//	                              │  ▲                        │
//	              业务失败/崩溃回退 │  │ 超时后重新认领          │ 结果 TTL 到期
//	                              ▼  │                        ▼
//	                            空(absent)            已过期(expired)
//	                              ▲                        │
//	                              └──── 回收/重新认领 ◀────┘
//
// 占位态必须独立于有结果态：占位行里还没有响应，并发后来者只能等待，
// 不能把占位行里的空响应当成首次结果读走（否则第二个请求拿到空响应）。
package idem

import (
	"sync"
	"time"

	"gosvc/internal/model"
)

// State 是幂等键的逻辑状态。
type State int

const (
	// StateAbsent 是空：表中没有该键，或过期行已被回收。
	StateAbsent State = iota
	// StatePending 是占位：首个请求已原子认领键，业务正在执行，结果尚未产生。
	StatePending
	// StateDone 是有结果：业务成功完成，响应已写入，后续同键请求直接复用。
	StateDone
	// StateExpired 是已过期：占位超过占位 TTL，或结果超过结果 TTL；
	// 该状态由时间派生，行在被清扫或被新请求认领时回到空/占位。
	StateExpired
)

// String 返回状态的稳定英文标识，便于日志与对账记录使用。
func (st State) String() string {
	switch st {
	case StatePending:
		return "pending"
	case StateDone:
		return "done"
	case StateExpired:
		return "expired"
	default:
		return "absent"
	}
}

// Label 返回状态的中文名称。
func (st State) Label() string {
	switch st {
	case StatePending:
		return "占位"
	case StateDone:
		return "有结果"
	case StateExpired:
		return "已过期"
	default:
		return "空"
	}
}

// DefaultPendingTTL 是占位默认存活时间：占位超过该时间仍未提交结果，
// 视为认领者卡死/崩溃，占位逻辑过期并允许其他请求重新认领。
const DefaultPendingTTL = 2 * time.Second

// Config 是幂等表参数。零值字段会回落到默认值。
type Config struct {
	// ResultTTL 是“有结果”的存活时间（对应 api.Options.IdemTTL）。
	ResultTTL time.Duration
	// PendingTTL 是“占位”的超时时间；任务约定实验取 2 秒。
	PendingTTL time.Duration
}

type entry struct {
	// state 是行的存储态，只取 StatePending / StateDone；
	// StateExpired 由 now 与 at/TTL 比较派生，不单独落状态。
	state State
	resp  *model.Resp   // 仅 StateDone 时有意义
	at    time.Time     // 占位认领时间，或结果写入时间
	done  chan struct{} // 占位离开 P 时关闭：成功提交、失败回退或超时回收
}

// Store 是带 TTL 与三态状态机的幂等表。
type Store struct {
	resultTTL  time.Duration
	pendingTTL time.Duration
	mu         sync.Mutex
	m          map[string]*entry
}

// New 建表，结果 TTL 为 ttl，占位 TTL 取 DefaultPendingTTL（2s）。
func New(ttl time.Duration) *Store {
	return NewConfig(Config{ResultTTL: ttl, PendingTTL: DefaultPendingTTL})
}

// NewConfig 按配置建表。
func NewConfig(cfg Config) *Store {
	if cfg.ResultTTL <= 0 {
		cfg.ResultTTL = 60 * time.Second
	}
	if cfg.PendingTTL <= 0 {
		cfg.PendingTTL = DefaultPendingTTL
	}
	return &Store{
		resultTTL:  cfg.ResultTTL,
		pendingTTL: cfg.PendingTTL,
		m:          map[string]*entry{},
	}
}

// PendingTTL 返回占位超时。
func (s *Store) PendingTTL() time.Duration { return s.pendingTTL }

// ResultTTL 返回结果 TTL。
func (s *Store) ResultTTL() time.Duration { return s.resultTTL }

// Len 返回当前未过期的条目数（过期行先回收）。
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gcLocked(time.Now())
	return len(s.m)
}

// Status 返回键的逻辑状态。键不存在时返回 StateAbsent 与 ok=false。
// 该方法不触发回收，StateExpired 由 TTL 实时派生，便于对账观测 P→E 迁移。
func (s *Store) Status(key string) (State, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[key]
	if !ok {
		return StateAbsent, false
	}
	return s.logicalStateLocked(e, time.Now()), true
}

// logicalStateLocked 按时间把存储态折算成逻辑三态。
func (s *Store) logicalStateLocked(e *entry, now time.Time) State {
	age := now.Sub(e.at)
	switch e.state {
	case StatePending:
		if age >= s.pendingTTL {
			return StateExpired
		}
		return StatePending
	case StateDone:
		if age >= s.resultTTL {
			return StateExpired
		}
		return StateDone
	default:
		return StateAbsent
	}
}

// gcLocked 回收所有逻辑过期行。过期占位行必须关闭其 done，
// 否则正在等待该占位的协程会永久阻塞。调用方必须持有 s.mu。
func (s *Store) gcLocked(now time.Time) {
	for k, e := range s.m {
		if s.logicalStateLocked(e, now) == StateExpired {
			s.reapLocked(k, e)
		}
	}
}

// reapLocked 删除一行；若它是尚未收尾的占位，关闭 done 唤醒等待者。
// 调用方必须持有 s.mu。
func (s *Store) reapLocked(key string, e *entry) {
	delete(s.m, key)
	if e.state == StatePending {
		// 占位只有一条收尾路径会关闭 done：owner 提交/回退，或这里超时回收。
		// 两处靠 map 中指针的 CAS 互斥，不会重复 close。
		close(e.done)
	}
}

// Do 同键只执行一次。第二个返回值表示本次响应是否来自缓存（命中已完成结果）。
//
// 并发语义：
//   - 第一个请求原子插入占位并执行 fn（owner，返回 hit=false）；
//   - 同键的其他请求看到占位后阻塞等待，直到占位收尾，再读取有结果并返回副本；
//   - 占位超时或 owner 失败回退后，等待者中会有一个重新认领并执行；
//   - 已过期的结果不会被复用，下一个请求重新认领执行。
func (s *Store) Do(key string, fn func() *model.Resp) (*model.Resp, bool) {
	for {
		s.mu.Lock()
		s.gcLocked(time.Now())

		e, ok := s.m[key]
		if !ok {
			// 空 → 占位：原子认领。
			e = &entry{state: StatePending, at: time.Now(), done: make(chan struct{})}
			s.m[key] = e
			s.mu.Unlock()
			return s.runOwner(key, e, fn)
		}

		switch s.logicalStateLocked(e, time.Now()) {
		case StateDone:
			// 有结果 → 直接复用响应副本，绝不能把占位行读到这里。
			resp := cloneResp(e.resp)
			s.mu.Unlock()
			return resp, true

		case StatePending:
			// 占位：等待 owner 收尾，而不是把空响应返回给调用方。
			done := e.done
			s.mu.Unlock()
			<-done
			continue

		case StateExpired:
			// 已过期 → 回收（E → 空）并唤醒旧等待者，下一轮重新认领（→ 占位）。
			s.reapLocked(key, e)
			s.mu.Unlock()
			continue
		}
	}
}

// runOwner 执行业务并完成占位的合法迁移：P → D（成功）或 P → 空（失败回退）。
func (s *Store) runOwner(key string, e *entry, fn func() *model.Resp) (*model.Resp, bool) {
	resp := fn()

	s.mu.Lock()
	defer s.mu.Unlock()

	// CAS：只有 map 里仍是自己这条占位时才能提交。
	// 若占位已因超时被回收并被新请求认领，本 owner 的结果不得发布。
	if cur, ok := s.m[key]; !ok || cur != e || e.state != StatePending {
		return resp, false
	}

	if resp == nil || resp.Code >= 500 {
		// 业务失败（含 panic 被上层恢复成 500）：占位回退到空，
		// 不缓存失败结果；关闭 done 后等待者可重新抢占执行。
		delete(s.m, key)
		close(e.done)
		if resp == nil {
			return &model.Resp{Code: 500}, false
		}
		return resp, false
	}

	// 占位 → 有结果：写入响应并唤醒所有等待者。
	e.state = StateDone
	e.resp = resp
	e.at = time.Now()
	close(e.done)
	return resp, false
}

// cloneResp 复制响应，使调用方修改 Body/Code 不污染缓存。
func cloneResp(r *model.Resp) *model.Resp {
	if r == nil {
		return &model.Resp{Code: 500}
	}
	cp := *r
	cp.Body = append([]byte(nil), r.Body...)
	return &cp
}
