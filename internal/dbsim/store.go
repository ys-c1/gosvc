package dbsim

import (
	"sync"
	"sync/atomic"
	"time"
)

// VersionStore 模拟主库提交序列与只读库的延迟可见性。
type VersionStore struct {
	lag     time.Duration
	mu      sync.Mutex
	commits []time.Time // commits[v-1] 是版本 v 的提交时刻
	visible atomic.Int64
}

// NewVersionStore 建版本库，副本可见性落后主库 lag。
func NewVersionStore(lag time.Duration) *VersionStore {
	return &VersionStore{lag: lag}
}

// Commit 在主库 at 时刻提交一个版本，lag 之后副本可见。
func (s *VersionStore) Commit(at time.Time) int64 {
	s.mu.Lock()
	s.commits = append(s.commits, at)
	v := int64(len(s.commits))
	s.mu.Unlock()
	time.AfterFunc(s.lag, func() {
		for {
			cur := s.visible.Load()
			if v <= cur || s.visible.CompareAndSwap(cur, v) {
				return
			}
		}
	})
	return v
}

// Visible 返回副本当前可见的版本。
func (s *VersionStore) Visible() int64 { return s.visible.Load() }

// Latest 返回主库最新提交版本。
func (s *VersionStore) Latest() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.commits))
}

// LagBehind 返回读到的版本 v 落后主库最新提交的时长（数据延迟）。
// 读主库时 v 即最新版本，结果恒为 0；读副本时约等于复制延迟。
func (s *VersionStore) LagBehind(v int64) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v <= 0 || len(s.commits) == 0 {
		return 0
	}
	return s.commits[len(s.commits)-1].Sub(s.commits[v-1])
}
