// Package health 做依赖健康聚合与优雅停机排空。
package health

import (
	"context"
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

// Drain 模拟优雅停机：先停止接新请求与新后台任务，再等在途请求和后台任务
// 一起排空到硬上限。只等请求不等后台任务会把跑到一半的导入直接强杀成半批，
// 因此两类工作共用同一停机语义与同一 deadline。
type Drain struct {
	mu       sync.Mutex
	inflight int                       // 在途请求
	tasks    map[int64]*taskHandle     // 在跑后台任务
	nextID   int64
	draining bool
	cancel   context.CancelFunc        // 停机时调用，向所有任务发取消信号
	ctx      context.Context           // 任务注册时继承
	poll     time.Duration             // Wait 轮询间隔，测试可调
}

// taskHandle 是一个已注册后台任务的句柄。
type taskHandle struct {
	id     int64
	name   string
	ctx    context.Context
	done   chan struct{}
	drain  *Drain
	once   sync.Once
}

// NewDrain 建排空器。返回的 context 在 BeginShutdown 时被取消，
// 后台任务应监听它来响应停机。
func NewDrain() (*Drain, context.Context) {
	ctx, cancel := context.WithCancel(context.Background())
	return &Drain{
		tasks: map[int64]*taskHandle{},
		ctx:   ctx,
		cancel: cancel,
		poll:  time.Millisecond,
	}, ctx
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

// Inflight 返回在途请求数。
func (d *Drain) Inflight() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.inflight
}

// RegisterTask 登记一个后台任务（如批量导入）。停机中拒绝登记，返回 nil。
// 任务必须对返回句柄调用 Done（通常 defer），否则排空空等至硬上限。
// 返回的 ctx 在停机开始时取消，任务应在批次边界检查并自行收尾/回滚半批。
func (d *Drain) RegisterTask(name string) (*taskHandle, context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.draining {
		return nil, nil
	}
	d.nextID++
	h := &taskHandle{
		id:   d.nextID,
		name: name,
		ctx:  d.ctx,
		done: make(chan struct{}),
		drain: d,
	}
	d.tasks[h.id] = h
	return h, d.ctx
}

// Done 标记后台任务结束。
func (h *taskHandle) Done() {
	h.once.Do(func() {
		close(h.done)
		h.drain.mu.Lock()
		delete(h.drain.tasks, h.id)
		h.drain.mu.Unlock()
	})
}

// Name 返回任务名（日志/审计用）。
func (h *taskHandle) Name() string { return h.name }

// TaskCount 返回在跑后台任务数。
func (d *Drain) TaskCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.tasks)
}

// StopAccepting 进入停机中：拒绝新请求与新任务，并向已登记任务发取消信号。
// 返回 false 表示本来就是停机态。
func (d *Drain) StopAccepting() bool {
	d.mu.Lock()
	if d.draining {
		d.mu.Unlock()
		return false
	}
	d.draining = true
	d.mu.Unlock()
	d.cancel() // 锁外调用，避免任务在持锁路径上同步收尾
	return true
}

// Draining 报告是否已进入停机。
func (d *Drain) Draining() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.draining
}

// Wait 等到在途请求与后台任务全部清零，或硬上限 timeout 到期。
// 返回 true 表示完整排空；false 表示触顶，remaining 给出触顶时仍未结束的
// 请求数与任务数，调用方据此强杀并记录半批/未完成事件。timeout<=0 时只看当前快照。
func (d *Drain) Wait(timeout time.Duration) (ok bool, remaining Remaining) {
	if timeout <= 0 {
		d.mu.Lock()
		reqs, tasks := d.inflight, len(d.tasks)
		d.mu.Unlock()
		return reqs == 0 && tasks == 0, Remaining{Requests: reqs, Tasks: tasks}
	}
	deadline := time.Now().Add(timeout)
	for {
		d.mu.Lock()
		reqs, tasks := d.inflight, len(d.tasks)
		d.mu.Unlock()
		if reqs == 0 && tasks == 0 {
			return true, Remaining{}
		}
		if !time.Now().Before(deadline) {
			return false, Remaining{Requests: reqs, Tasks: tasks}
		}
		time.Sleep(d.poll)
	}
}

// Remaining 是硬上限触顶时仍未排空的工作量。
type Remaining struct {
	Requests int
	Tasks    int
}

// Shutdown 是停机的完整编排：停止接入 → 发取消信号 → 在硬上限内等待。
// 硬上限是总等待时间的硬边界：任务卡死（不响应 ctx）时最多等 cap，
// 不会无限拖发布；cap 内跑完的任务正常提交，触顶未完成的由调用方强杀并补偿。
func (d *Drain) Shutdown(cap time.Duration) (drained bool, remaining Remaining) {
	d.StopAccepting()
	return d.Wait(cap)
}
