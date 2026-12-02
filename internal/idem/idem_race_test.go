package idem

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gosvc/internal/model"
)

// TestDoExecutesTwiceForConcurrentSameKey 是现状的特征测试：
// 两个调用方在首次执行尚未结束时并发进入 Do，二者都会执行 fn ——
// 因为 Do 的“查表”与“登记”之间不持锁（见 idem.go 的 Do 实现），
// 这正是定时任务与手动触发之间“检查与执行分离”的双跑模式。
func TestDoExecutesTwiceForConcurrentSameKey(t *testing.T) {
	s := New(time.Minute)
	var calls atomic.Int32
	entered := make(chan struct{}, 2)
	release := make(chan struct{})

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s.Do("job:settle:tenant=acme:date=20261203:batch=1", func() *model.Resp {
				calls.Add(1)
				entered <- struct{}{}
				<-release // 两路都进入后才放行，稳定复现交错
				return &model.Resp{Code: 202}
			})
		}()
	}
	close(start)
	<-entered
	<-entered
	close(release)
	wg.Wait()

	if got := calls.Load(); got != 2 {
		t.Fatalf("无互斥时同键并发应执行 2 次，实为 %d", got)
	}
}

// TestAtomicPlaceholderRunsOnce 是对照：把“检查+登记”合并成一次原子
// CAS（互斥键 TryLock 语义），同键并发只有一个调用方能执行，
// 败者立即拿到 409 风格的明确反馈而不是静默再跑一遍。
func TestAtomicPlaceholderRunsOnce(t *testing.T) {
	var placeholder atomic.Bool // false=空闲，CAS 成功者持有
	var calls atomic.Int32
	tryRun := func(held, release chan struct{}) (ran bool, status int) {
		if !placeholder.CompareAndSwap(false, true) {
			return false, 409 // JOB_ALREADY_RUNNING
		}
		calls.Add(1)
		if held != nil {
			close(held) // 通知主协程：锁已持有
			<-release   // 持锁等待，保证竞争者在持锁窗口内到达
		}
		placeholder.Store(false)
		return true, 202
	}

	held := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	go func() { // 定时路：先拿到互斥键并保持
		_, st := tryRun(held, release)
		if st != 202 {
			t.Errorf("定时路应获锁成功，实为 %d", st)
		}
		close(done)
	}()
	<-held // 确认定时路正持锁

	ran, st := tryRun(nil, nil) // 手动路：持锁窗口内抢键
	if ran || st != 409 {
		t.Fatalf("手动路应被 409 拒绝且不执行，得到 ran=%v status=%d", ran, st)
	}
	close(release)
	<-done

	if calls.Load() != 1 {
		t.Fatalf("互斥键下应恰好执行 1 次，实为 %d 次", calls.Load())
	}
}
