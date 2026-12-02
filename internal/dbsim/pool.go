// Package dbsim 模拟主库/只读库连接池、查询路由与复制延迟，
// 用于验证“只读查询挤占写连接”与“读写分离”的排队行为。
package dbsim

import (
	"context"
	"sync/atomic"
	"time"
)

// Pool 是固定大小的连接池，获取时记录排队等待时长。
type Pool struct {
	name  string
	slots chan struct{}
	inUse atomic.Int64
}

// NewPool 建一个容量为 size 的连接池。
func NewPool(name string, size int) *Pool {
	return &Pool{name: name, slots: make(chan struct{}, size)}
}

// Name 返回池名。
func (p *Pool) Name() string { return p.name }

// Acquire 取一条连接，返回排队等待时长；超过 maxWait 或 ctx 取消则失败。
// 等待者按到达顺序（FIFO）被唤醒，与真实连接池一致。
func (p *Pool) Acquire(ctx context.Context, maxWait time.Duration) (time.Duration, bool) {
	start := time.Now()
	t := time.NewTimer(maxWait)
	defer t.Stop()
	select {
	case p.slots <- struct{}{}:
		p.inUse.Add(1)
		return time.Since(start), true
	case <-ctx.Done():
		return time.Since(start), false
	case <-t.C:
		return time.Since(start), false
	}
}

// Release 归还一条连接。
func (p *Pool) Release() {
	p.inUse.Add(-1)
	<-p.slots
}

// InUse 返回当前占用中的连接数。
func (p *Pool) InUse() int { return int(p.inUse.Load()) }
