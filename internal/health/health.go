// Package health 做依赖健康聚合与优雅停机排空。
package health

import (
	"sync"
	"time"
)

// Check 返回 nil 表示健康。
type Check func() error

// Aggregate 并发跑全部检查，任一失败即判不健康。超时的检查记为 timeout。
func Aggregate(checks map[string]Check, timeout time.Duration) (bool, map[string]string) {
	detail := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	ok := true
	for name, fn := range checks {
		wg.Add(1)
		go func(name string, fn Check) {
			defer wg.Done()
			done := make(chan error, 1)
			go func() { done <- fn() }()
			select {
			case err := <-done:
				mu.Lock()
				if err != nil {
					ok = false
					detail[name] = err.Error()
				} else {
					detail[name] = "ok"
				}
				mu.Unlock()
			case <-time.After(timeout):
				mu.Lock()
				ok = false
				detail[name] = "timeout"
				mu.Unlock()
			}
		}(name, fn)
	}
	wg.Wait()
	return ok, detail
}

// Drain 模拟优雅停机：先停止接新请求，再等在途请求排空到 deadline。
type Drain struct {
	mu       sync.Mutex
	inflight int
	draining bool
}

// Enter 请求进入；停机中返回 false。
func (d *Drain) Enter() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.draining {
		return false
	}
	d.inflight++
	return true
}

// Leave 请求离开。
func (d *Drain) Leave() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.inflight > 0 {
		d.inflight--
	}
}

// Inflight 返回在途数。
func (d *Drain) Inflight() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.inflight
}

// StopAccepting 进入停机中。返回 false 表示本来就是停机态。
func (d *Drain) StopAccepting() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.draining {
		return false
	}
	d.draining = true
	return true
}

// Wait 等到在途清零或超时，返回是否排空完成。
func (d *Drain) Wait(timeout time.Duration) bool {
	end := time.Now().Add(timeout)
	for time.Now().Before(end) {
		if d.Inflight() == 0 {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return d.Inflight() == 0
}
