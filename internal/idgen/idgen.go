// Package idgen 发号器：毫秒时间戳左移拼序列，带单调水位保护。
//
// 号格式：id = (t & epochMask) << SeqBits | seq，t 为毫秒时间戳。
// 设计上的两个关键点：
//   - 只用 (t, seq) 而不记录历史时，时钟回拨 D 秒会重发回拨前 D 秒的号，
//     重复量 = D × 发号速率（见 artifacts/clock-rollback.md 第一节）。
//   - Wait=true 时逻辑时间取 max(wall, highWater)，回拨期间停在原地，
//     用阻塞 D 秒换零重号（第二节）。
package idgen

import (
	"sync"
	"time"
)

const (
	// EpochBits 是号里时间戳占的位数。
	EpochBits = 20
	// SeqBits 是号里序列占的位数。
	SeqBits = 20
	// MaxSeq 是单毫秒内可发的最大序列。
	MaxSeq = 1<<SeqBits - 1
)

// Gen 是发号器。同一实例内并发安全。
type Gen struct {
	Wait bool // 回拨时等待（规则 2）。false 时直接按回拨后的时钟发号，会重号。

	mu        sync.Mutex
	now       func() time.Time
	sleep     func(time.Duration)
	highWater int64 // 已发出的最大毫秒时间戳
	lastTS    int64 // 上一次发号用的毫秒时间戳
	seq       int64 // lastTS 内已发序列
}

// New 建发号器。now/sleep 为 nil 时用 time.Now/time.Sleep。
func New(wait bool, now func() time.Time, sleep func(time.Duration)) *Gen {
	if now == nil {
		now = time.Now
	}
	if sleep == nil {
		sleep = time.Sleep
	}
	return &Gen{Wait: wait, now: now, sleep: sleep, lastTS: -1, seq: -1}
}

// Next 发一个号，返回号与本次因回拨阻塞的时长。
//
// Wait=true 时阻塞在锁内完成，因此回拨期间所有发号调用串行排队——
// 这就是“等待”的代价，下单路径会在发号点堆积。
func (g *Gen) Next() (int64, time.Duration, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	wall := g.now().UnixMilli()
	var blocked time.Duration
	// 仅当严格低于水位才阻塞；等于水位是同毫秒内继续发序列，不该等。
	if g.Wait && wall < g.highWater {
		blocked = time.Duration(g.highWater-wall+1) * time.Millisecond
		g.sleep(blocked)
		wall = g.now().UnixMilli()
	}

	var ts int64
	if wall > g.highWater {
		g.highWater = wall
	}
	// 序列只对“同一毫秒”自增；毫秒一变就归零。
	// 回拨后自增水位不后退，但 lastTS 按回拨后的时钟走，
	// 因此重放区间里每个毫秒都从 seq=0 重新发，正是撞号来源。
	if wall == g.lastTS {
		g.seq++
	} else {
		g.seq = 0
	}
	g.lastTS = wall
	ts = wall

	if g.seq > MaxSeq {
		return 0, blocked, ErrSeqOverflow
	}
	return (ts&(1<<EpochBits-1))<<SeqBits | g.seq, blocked, nil
}

// HighWater 返回已发出的最大毫秒时间戳，用于观测回拨幅度。
func (g *Gen) HighWater() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.highWater
}
