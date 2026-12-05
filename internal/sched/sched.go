package sched

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Scheduler 是真实（非模拟）周期调度器。
//
// 它把 virtual.go 里的三种策略落到真实 goroutine 上：Bare 每次触发都新开副本；
// Skip 用 Guard 的 TryAcquire 拦截重入；Queue 用容量 1 的 worker 串行消化。
type Scheduler struct {
	period   time.Duration
	work     func()
	mode     Mode
	guard    Guard
	queueCap int

	inflight atomic.Int64
	peak     atomic.Int64
	reentry  atomic.Int64
	drops    atomic.Int64

	enqueue chan struct{} // Queue 模式的触发队列
	done    chan struct{} // Run 退出时关闭
	wg      sync.WaitGroup
}

// NewScheduler 建调度器。guard 在 Skip/Queue 模式必填；queueCap<=0 表示无界队列。
func NewScheduler(mode Mode, guard Guard, period time.Duration, queueCap int, work func()) *Scheduler {
	return &Scheduler{
		period:   period,
		work:     work,
		mode:     mode,
		guard:    guard,
		queueCap: queueCap,
		done:     make(chan struct{}),
	}
}

// Run 阻塞直到 ctx 取消。Ticker 自身只保证“到点投递”，不关心上一轮是否结束。
func (s *Scheduler) Run(ctx context.Context) {
	defer close(s.done)
	workerDone := make(chan struct{})
	if s.mode == Queue {
		cap := s.queueCap
		if cap <= 0 {
			cap = 1 << 14 // 无界语义：给足缓冲，仅受内存约束
		}
		s.enqueue = make(chan struct{}, cap)
		go func() { defer close(workerDone); s.worker(ctx) }()
	}

	ticker := time.NewTicker(s.period)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if s.mode == Queue {
				<-workerDone // 只等自己启动的 worker，不等 wg 里的工作副本
			}
			return
		case <-ticker.C:
			s.Tick()
		}
	}
}

// Tick 处理一次触发，单独暴露以便测试直接驱动、不依赖真实计时。
func (s *Scheduler) Tick() {
	switch s.mode {
	case Bare:
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.enter(true) // Bare 不拦截，重入由 enter 统计
			s.work()
			s.leave()
		}()
	case Skip:
		if !s.guard.TryAcquire() {
			s.drops.Add(1)
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.guard.Release()
			s.enter(false) // 抢到锁才进，enter 不会再看到在途副本
			s.work()
			s.leave()
		}()
	case Queue:
		if s.queueCap > 0 {
			select {
			case s.enqueue <- struct{}{}:
			default: // 有界队列满：退化为跳过，避免阻塞 ticker 线程
				s.drops.Add(1)
			}
			return
		}
		s.enqueue <- struct{}{} // 无界：只受内存约束，不丢弃
	}
}

// worker 是 Queue 模式唯一的串行执行者：同一时刻只有一个 work 在跑。
func (s *Scheduler) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.enqueue:
			s.guard.Acquire()
			s.enter(false)
			s.work()
			s.leave()
			s.guard.Release()
		}
	}
}

// enter 登记一个副本启动，维护在途峰值与重入计数。
func (s *Scheduler) enter(allowReentry bool) {
	n := s.inflight.Add(1)
	for {
		p := s.peak.Load()
		if n <= p || s.peak.CompareAndSwap(p, n) {
			break
		}
	}
	if allowReentry && n > 1 {
		s.reentry.Add(1)
	}
}

func (s *Scheduler) leave() { s.inflight.Add(-1) }

// Wait 等待所有已启动副本结束（用于优雅停机）。
func (s *Scheduler) Wait() { s.wg.Wait() }

// Done 在 Run 协程完全退出后关闭，用于确认它不再访问任何共享状态。
func (s *Scheduler) Done() <-chan struct{} { return s.done }

func (s *Scheduler) Inflight() int64  { return s.inflight.Load() }
func (s *Scheduler) Peak() int64      { return s.peak.Load() }
func (s *Scheduler) Reentries() int64 { return s.reentry.Load() }
func (s *Scheduler) Drops() int64     { return s.drops.Load() }
