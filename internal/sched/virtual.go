package sched

import (
	"container/heap"
	"sort"
)

// Mode 是调度器在“触发点上一轮还没结束”时的处置策略。
type Mode string

const (
	// Bare 无拦截：到点就起，不管在途，必然重入。
	Bare Mode = "bare"
	// Skip 跳过：拿不到互斥量就丢弃本次触发，不重入但丢触发。
	Skip Mode = "skip"
	// Queue 排队：触发入队，串行执行，不重入但会积压。
	Queue Mode = "queue"
)

// Rec 是一次任务运行（或一次被处置的触发）的日志记录。
type Rec struct {
	Seq     int    // 触发序号（第几个周期触发）
	StartAt int64  // 开始时刻（虚拟时间单位）
	EndAt   int64  // 结束时刻；被跳过/未启动为 0
	Reentry bool   // 开始时是否已有别的副本在跑
	Dropped bool   // 该触发是否被跳过丢弃
	Queued  bool   // 该触发是否曾排队等待
	Guard   string // 使用的互斥手段
}

// Stats 是一次模拟的汇总。
type Stats struct {
	Mode         Mode
	Guard        string
	Ticks        int // 触发总数
	Starts       int // 实际启动的副本数
	Reentries    int // 重入次数（启动时已有在途副本）
	Drops        int // 被跳过的触发数
	PeakInflight int // 峰值同时在跑副本数
	PeakQueued   int // 峰值排队深度
	Recs         []Rec
}

// endEvent 是一次运行的结束时刻，用最小堆按结束先后弹出。
type endEvent struct{ endAt int64 }

type endHeap []endEvent

func (h endHeap) Len() int           { return len(h) }
func (h endHeap) Less(i, j int) bool { return h[i].endAt < h[j].endAt }
func (h endHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *endHeap) Push(x any)        { *h = append(*h, x.(endEvent)) }
func (h *endHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

// SimConfig 是一次确定性模拟的输入。时间单位任意（下文统一用“分钟”）。
type SimConfig struct {
	Period   int64 // 触发周期 T
	Duration int64 // 单次运行时长 D（固定值，确定性）
	Ticks    int   // 模拟多少个触发
	Mode     Mode
	Guard    Guard // Skip/Queue 使用；Bare 可为 nil
	QueueCap int   // Queue 模式队列上限，0 表示无界；满则退化为跳过
}

// Simulate 跑确定性模拟。约定：每个触发点先结算“恰在此刻结束”的运行、
// 再处理本次触发——即边界处结束的副本不再算占用，与 ceil(D/T) 公式一致。
func Simulate(c SimConfig) Stats {
	st := Stats{Mode: c.Mode}
	if c.Guard != nil {
		st.Guard = c.Guard.Name()
	}
	ends := &endHeap{}
	heap.Init(ends)
	busy := false // Skip/Queue：互斥量是否被持有
	depth := 0    // Queue：排队中的触发数

	for seq := 1; seq <= c.Ticks; seq++ {
		now := int64(seq) * c.Period
		st.Ticks++

		// 1) 先结算在此刻（含）之前结束的运行。
		st.settle(ends, c, now, &busy, &depth)

		// 2) 再处理本次触发。
		switch c.Mode {
		case Bare:
			has := ends.Len() > 0
			st.startRun(ends, Rec{Seq: seq, StartAt: now, EndAt: now + c.Duration, Reentry: has})
		case Skip:
			if busy || !c.Guard.TryAcquire() {
				st.Drops++
				st.Recs = append(st.Recs, Rec{Seq: seq, StartAt: now, Dropped: true, Guard: st.Guard})
				continue
			}
			busy = true
			st.startRun(ends, Rec{Seq: seq, StartAt: now, EndAt: now + c.Duration, Guard: st.Guard})
		case Queue:
			if busy {
				if c.QueueCap > 0 && depth >= c.QueueCap {
					st.Drops++
					st.Recs = append(st.Recs, Rec{Seq: seq, StartAt: now, Dropped: true, Guard: st.Guard})
					continue
				}
				depth++
				if depth > st.PeakQueued {
					st.PeakQueued = depth
				}
				st.Recs = append(st.Recs, Rec{Seq: seq, StartAt: now, Queued: true, Guard: st.Guard})
				continue
			}
			c.Guard.Acquire()
			busy = true
			st.startRun(ends, Rec{Seq: seq, StartAt: now, EndAt: now + c.Duration, Guard: st.Guard})
		}
	}
	// 收尾：把窗口内最后一个触发点之后结束的运行结算掉；
	// Queue 模式继续排空积压，让每个已入队触发都真正执行（虚拟时间可以越过窗口）。
	horizon := int64(c.Ticks+1) * c.Period
	for {
		st.settle(ends, c, horizon, &busy, &depth)
		if c.Mode != Queue || depth == 0 && ends.Len() == 0 {
			break
		}
		horizon += c.Duration
	}
	return st
}

// settle 弹出所有 endAt <= now 的结束事件；Skip 释放互斥量，
// Queue 释放后若队列有积压则立即接续一个（同一把锁，串行）。
func (st *Stats) settle(ends *endHeap, c SimConfig, now int64, busy *bool, depth *int) {
	for ends.Len() > 0 && (*ends)[0].endAt <= now {
		heap.Pop(ends)
		if c.Mode == Bare {
			continue
		}
		c.Guard.Release()
		*busy = false
		if c.Mode == Queue && *depth > 0 {
			*depth--
			*busy = true
			c.Guard.Acquire()
			st.dequeueRun(ends, now, c.Duration) // 原地回填排队记录，不重复追加
		}
	}
}

// dequeueRun 取最早一条排队记录，原地回填实际开始/结束时刻并登记结束事件。
// 排队触发与它最终对应的运行是同一条日志，不重复追加。
func (st *Stats) dequeueRun(ends *endHeap, now, duration int64) {
	idx := -1
	for i := range st.Recs {
		if st.Recs[i].Queued && st.Recs[i].EndAt == 0 {
			idx = i
			break
		}
	}
	r := &st.Recs[idx]
	r.StartAt, r.EndAt = now, now+duration
	st.Starts++
	heap.Push(ends, endEvent{endAt: r.EndAt})
	if ends.Len() > st.PeakInflight {
		st.PeakInflight = ends.Len()
	}
}

// startRun 登记一次启动并更新在途峰值。
func (st *Stats) startRun(ends *endHeap, r Rec) {
	st.Starts++
	if r.Reentry {
		st.Reentries++
	}
	heap.Push(ends, endEvent{endAt: r.EndAt})
	if ends.Len() > st.PeakInflight {
		st.PeakInflight = ends.Len()
	}
	st.Recs = append(st.Recs, r)
}

// SortedRecs 返回按开始时刻、再按触发序号排序的运行日志。
func (st Stats) SortedRecs() []Rec {
	out := make([]Rec, len(st.Recs))
	copy(out, st.Recs)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].StartAt != out[j].StartAt {
			return out[i].StartAt < out[j].StartAt
		}
		return out[i].Seq < out[j].Seq
	})
	return out
}
