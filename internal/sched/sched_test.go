package sched

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// guards 返回本进程可用的三种互斥手段，方案数与此列表长度一致。
func guards() []Guard {
	return []Guard{&MutexGuard{}, NewChanGuard(), &AtomicGuard{}}
}

// TestGuards_MutualExclusion 验证三种手段都满足“同一时刻只有一个持有者”，
// 且 TryAcquire 在被占时返回 false（跳过策略的前提）。
func TestGuards_MutualExclusion(t *testing.T) {
	for _, g := range guards() {
		g := g
		t.Run(g.Name(), func(t *testing.T) {
			if !g.TryAcquire() {
				t.Fatal("首次 TryAcquire 应成功")
			}
			if g.TryAcquire() {
				t.Fatal("持有期间第二次 TryAcquire 必须失败")
			}
			g.Release()
			if !g.TryAcquire() {
				t.Fatal("释放后应能再次获取")
			}
			g.Release()

			// 阻塞获取在释放后必须能拿到。
			g.Acquire()
			acquired := make(chan struct{})
			go func() { g.Acquire(); close(acquired); g.Release() }()
			select {
			case <-acquired:
				t.Fatal("占用期间 Acquire 不应返回")
			case <-time.After(20 * time.Millisecond):
			}
			g.Release() // 主协程只释放自己持有的那把锁
			select {
			case <-acquired:
			case <-time.After(time.Second):
				t.Fatal("释放后阻塞的 Acquire 应返回")
			}
		})
	}
}

// TestGuards_ConcurrentNeverOverlap 高并发抢占，用计数器证明无任何两个持有者重叠。
func TestGuards_ConcurrentNeverOverlap(t *testing.T) {
	for _, g := range guards() {
		g := g
		t.Run(g.Name(), func(t *testing.T) {
			var holders, maxHolders int32
			var mu sync.Mutex
			var wg sync.WaitGroup
			for i := 0; i < 200; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					g.Acquire()
					mu.Lock()
					holders++
					if holders > maxHolders {
						maxHolders = holders
					}
					mu.Unlock()
					time.Sleep(time.Microsecond)
					mu.Lock()
					holders--
					mu.Unlock()
					g.Release()
				}()
			}
			wg.Wait()
			if maxHolders != 1 {
				t.Fatalf("%s 出现重叠持有者，峰值=%d，应为 1", g.Name(), maxHolders)
			}
		})
	}
}

// ceilDiv 返回 ceil(a/b)，是重入公式的整数实现。
func ceilDiv(a, b int64) int64 { return (a + b - 1) / b }

// TestSim_BareReentry 证明：运行时长 D 超过周期 T 时必然重入，
// 峰值副本数 = ceil(D/T)，峰值重入副本 = ceil((D-T)/T)，与超期时长正相关。
func TestSim_BareReentry(t *testing.T) {
	const T, ticks int64 = 60, 10
	cases := []struct {
		dur         int64
		wantPeak    int64
		wantReentry int64
	}{
		{10, 1, 0},  // 10 分钟：D<T，不重入
		{60, 1, 0},  // 恰为一个周期：边界处结束，不重叠
		{80, 2, 1},  // 1 小时 20 分：超期 20 分，峰值 2 副本、1 重入
		{120, 2, 1}, // 2 小时：超期 1 周期，峰值 2 副本
		{180, 3, 2}, // 3 小时（补样）：超期 2 周期，台阶跳到 3 副本、2 重入
	}
	var prev int64 = -1
	for _, tc := range cases {
		st := Simulate(SimConfig{Period: T, Duration: tc.dur, Ticks: int(ticks), Mode: Bare})
		if int64(st.PeakInflight) != tc.wantPeak {
			t.Errorf("D=%d 峰值副本=%d 期望 %d", tc.dur, st.PeakInflight, tc.wantPeak)
		}
		// 公式独立复算。
		if got := ceilDiv(tc.dur, T); got != tc.wantPeak {
			t.Errorf("ceil(D/T)=%d 与期望峰值 %d 不符", got, tc.wantPeak)
		}
		if got := ceilDiv(tc.dur-T, T); got != tc.wantReentry {
			t.Errorf("ceil((D-T)/T)=%d 与期望重入 %d 不符", got, tc.wantReentry)
		}
		// 观察窗内每次“撞上在途副本”的触发都被计为重入事件。
		if tc.wantReentry > 0 && st.Reentries == 0 {
			t.Errorf("D=%d 超期却未观测到任何重入事件", tc.dur)
		}
		// 单调性：峰值重入随 D 台阶式上升（正相关）。
		if int64(st.PeakInflight)-1 < prev {
			t.Errorf("重入随超期非单调：D=%d", tc.dur)
		}
		prev = int64(st.PeakInflight) - 1
	}
}

// TestSim_SkipAndQueueBlockReentry 对三种互斥手段分别验证：
// Skip/Queue 都把峰值副本压到 1（挡住重入），代价分别是丢触发 / 积压。
func TestSim_SkipAndQueueBlockReentry(t *testing.T) {
	const T, D, ticks int64 = 60, 80, 10 // 1h 周期、1h20m 时长
	for _, g := range guards() {
		g := g
		t.Run(g.Name()+"-skip", func(t *testing.T) {
			st := Simulate(SimConfig{Period: T, Duration: D, Ticks: int(ticks), Mode: Skip, Guard: g})
			if st.PeakInflight != 1 || st.Reentries != 0 {
				t.Fatalf("Skip 未挡住重入：峰值=%d 重入=%d", st.PeakInflight, st.Reentries)
			}
			if st.Drops == 0 {
				t.Fatal("D>T 时 Skip 必须丢弃部分触发，但 Drops=0")
			}
			if st.Starts+st.Drops != st.Ticks {
				t.Fatalf("触发去向不平：启动 %d + 丢弃 %d != 触发 %d", st.Starts, st.Drops, st.Ticks)
			}
		})

		t.Run(g.Name()+"-queue", func(t *testing.T) {
			st := Simulate(SimConfig{Period: T, Duration: D, Ticks: int(ticks), Mode: Queue, Guard: g})
			if st.PeakInflight != 1 || st.Reentries != 0 {
				t.Fatalf("Queue 未挡住重入：峰值=%d 重入=%d", st.PeakInflight, st.Reentries)
			}
			if st.PeakQueued == 0 {
				t.Fatal("D>T 时 Queue 必须出现排队积压，但 PeakQueued=0")
			}
			if st.Drops != 0 || st.Starts != st.Ticks {
				t.Fatalf("无界队列不应丢触发：丢弃=%d 启动=%d 触发=%d", st.Drops, st.Starts, st.Ticks)
			}
		})

		t.Run(g.Name()+"-bounded-queue", func(t *testing.T) {
			st := Simulate(SimConfig{Period: T, Duration: D, Ticks: int(ticks), Mode: Queue, Guard: g, QueueCap: 1})
			if st.PeakInflight != 1 {
				t.Fatalf("有界队列仍出现重入：峰值=%d", st.PeakInflight)
			}
			if st.PeakQueued > 1 {
				t.Fatalf("队列深度超上限：峰值=%d", st.PeakQueued)
			}
			if st.Drops == 0 {
				t.Fatal("容量 1 且持续超期时，满队应退化为跳过并产生丢弃")
			}
		})
	}
}

// TestReal_BareOverlaps 真实调度器：D>T 时 Bare 必然出现副本重叠与重入。
func TestReal_BareOverlaps(t *testing.T) {
	var mu sync.Mutex
	var cur, maxCur int32
	work := func() {
		mu.Lock()
		cur++
		if cur > maxCur {
			maxCur = cur
		}
		mu.Unlock()
		time.Sleep(25 * time.Millisecond)
		mu.Lock()
		cur--
		mu.Unlock()
	}
	s := NewScheduler(Bare, nil, 10*time.Millisecond, 0, work)
	ctx, cancel := context.WithCancel(context.Background())
	go s.Run(ctx)
	time.Sleep(120 * time.Millisecond)
	cancel()
	<-s.Done()
	s.Wait()
	if maxCur < 2 {
		t.Fatalf("真实 Bare 调度未出现重叠副本，峰值=%d", maxCur)
	}
	if s.Reentries() == 0 {
		t.Fatal("真实 Bare 调度未统计到重入")
	}
}

// TestReal_SkipNoOverlap 真实调度器：Skip 在三种互斥手段下都不重叠，且有丢弃。
func TestReal_SkipNoOverlap(t *testing.T) {
	for _, g := range guards() {
		g := g
		t.Run(g.Name(), func(t *testing.T) {
			var mu sync.Mutex
			var cur, maxCur int32
			work := func() {
				mu.Lock()
				cur++
				if cur > maxCur {
					maxCur = cur
				}
				mu.Unlock()
				time.Sleep(25 * time.Millisecond)
				mu.Lock()
				cur--
				mu.Unlock()
			}
			s := NewScheduler(Skip, g, 10*time.Millisecond, 0, work)
			ctx, cancel := context.WithCancel(context.Background())
			go s.Run(ctx)
			time.Sleep(120 * time.Millisecond)
			cancel()
			<-s.Done()
			s.Wait()
			if maxCur != 1 {
				t.Fatalf("%s 出现重叠副本，峰值=%d", g.Name(), maxCur)
			}
			if s.Drops() == 0 {
				t.Fatalf("%s 持续超期却没有丢弃任何触发", g.Name())
			}
			if s.Reentries() != 0 {
				t.Fatalf("%s 统计到了重入，应为 0", g.Name())
			}
		})
	}
}

// TestReal_QueueSerial 真实调度器：Queue 串行不重叠、不丢弃，但完成滞后于触发。
func TestReal_QueueSerial(t *testing.T) {
	for _, g := range guards() {
		g := g
		t.Run(g.Name(), func(t *testing.T) {
			var mu sync.Mutex
			var cur, maxCur int32
			var done atomic.Int32
			work := func() {
				mu.Lock()
				cur++
				if cur > maxCur {
					maxCur = cur
				}
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
				mu.Lock()
				cur--
				mu.Unlock()
				done.Add(1)
			}
			s := NewScheduler(Queue, g, 8*time.Millisecond, 0, work)
			ctx, cancel := context.WithCancel(context.Background())
			go s.Run(ctx)
			time.Sleep(120 * time.Millisecond)
			cancel()
			<-s.Done()
			s.Wait()
			if maxCur != 1 {
				t.Fatalf("%s 队列执行出现重叠，峰值=%d", g.Name(), maxCur)
			}
			if s.Drops() != 0 {
				t.Fatalf("无界队列不应丢弃触发，Drops=%d", s.Drops())
			}
			if done.Load() == 0 {
				t.Fatal("队列任务未被执行")
			}
		})
	}
}
