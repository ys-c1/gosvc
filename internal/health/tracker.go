package health

import (
	"sort"
	"sync"
	"time"
)

// Tracker 是连接级在途台账。
//
// 背景：Drain 的 inflight 只由请求路径上显式 Enter/Leave 的短请求驱动；
// 长轮询连接在服务端挂起数十到数百秒，若处理器不调用 Enter/Leave，
// 它们对 Drain 完全不可见——Wait 会在长连接仍活着时就报告「已排空」。
//
// Tracker 把【每一条已被接受的连接】（普通短请求与长轮询一视同仁）登记在册，
// 停机顺序必须是：先关监听（不再有新连接），再 Wait 这个台账到上限。
type Tracker struct {
	mu     sync.Mutex
	active map[string]struct{}
	wg     sync.WaitGroup
}

// NewTracker 建一个空台账。
func NewTracker() *Tracker {
	return &Tracker{active: make(map[string]struct{})}
}

// Acquire 登记一条在途连接，返回幂等的释放函数。调用方通常这样用：
//
//	release := tr.Acquire(connID)
//	defer release()
func (t *Tracker) Acquire(id string) (release func()) {
	t.mu.Lock()
	if t.active == nil {
		t.active = make(map[string]struct{})
	}
	if _, exists := t.active[id]; !exists {
		t.active[id] = struct{}{}
		t.wg.Add(1)
	}
	t.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			if _, exists := t.active[id]; exists {
				delete(t.active, id)
				t.mu.Unlock()
				t.wg.Done()
			} else {
				t.mu.Unlock()
			}
		})
	}
}

// Active 返回当前在册连接数。
func (t *Tracker) Active() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.active)
}

// IDs 返回当前在册连接 ID 的有序快照（测试与证据记录用）。
func (t *Tracker) IDs() []string {
	t.mu.Lock()
	ids := make([]string, 0, len(t.active))
	for id := range t.active {
		ids = append(ids, id)
	}
	t.mu.Unlock()
	sort.Strings(ids)
	return ids
}

// Wait 等到全部连接释放或超时。超时返回 false（调用方应据此决定是否强拆）。
// timeout <= 0 时只做一次非阻塞检查。
func (t *Tracker) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()
	if timeout <= 0 {
		select {
		case <-done:
			return true
		default:
			return t.Active() == 0
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return t.Active() == 0
	}
}
