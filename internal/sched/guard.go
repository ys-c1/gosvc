// Package sched 处理周期任务的并发控制。
//
// 本包先在 virtual.go 里用确定性虚拟时钟复现“调度只看周期、不看上一轮是否结束”
// 导致的重入，再在本文件给出三种互斥手段，最后由 sched.go 拼成真实调度器。
package sched

import (
	"sync"
	"sync/atomic"
	"time"
)

// Guard 是“同一时刻只允许一个持有者”的互斥手段。
// TryAcquire 非阻塞：拿不到立即返回 false（对应跳过策略）。
// Acquire 阻塞：直到拿到为止（对应排队策略）。
type Guard interface {
	TryAcquire() bool
	Acquire()
	Release()
	Name() string
}

// MutexGuard 手段一：sync.Mutex。Go 1.18 起原生支持 TryLock。
type MutexGuard struct {
	mu sync.Mutex
}

func (g *MutexGuard) TryAcquire() bool { return g.mu.TryLock() }
func (g *MutexGuard) Acquire()         { g.mu.Lock() }
func (g *MutexGuard) Release()         { g.mu.Unlock() }
func (g *MutexGuard) Name() string     { return "sync.Mutex" }

// ChanGuard 手段二：容量为 1 的带缓冲 channel，即信号量。
// 写入占位、读出释放；满了写不进，天然表达“占用”。
type ChanGuard struct {
	ch chan struct{}
}

func NewChanGuard() *ChanGuard {
	g := &ChanGuard{ch: make(chan struct{}, 1)}
	return g
}

func (g *ChanGuard) TryAcquire() bool {
	select {
	case g.ch <- struct{}{}:
		return true
	default:
		return false
	}
}

func (g *ChanGuard) Acquire()     { g.ch <- struct{}{} }
func (g *ChanGuard) Release()     { <-g.ch }
func (g *ChanGuard) Name() string { return "channel(chan struct{},1)" }

// AtomicGuard 手段三：atomic.CompareAndSwap 自旋锁。
// 0=空闲，1=占用；CAS 成功即抢入，否则重试。
type AtomicGuard struct {
	state int32
}

func (g *AtomicGuard) TryAcquire() bool {
	return atomic.CompareAndSwapInt32(&g.state, 0, 1)
}

func (g *AtomicGuard) Acquire() {
	for !atomic.CompareAndSwapInt32(&g.state, 0, 1) {
		// 让出时间片，避免纯自旋空转烧 CPU。
		time.Sleep(time.Microsecond)
	}
}

func (g *AtomicGuard) Release()     { atomic.StoreInt32(&g.state, 0) }
func (g *AtomicGuard) Name() string { return "atomic.CAS" }
