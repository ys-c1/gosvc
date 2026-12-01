package health

import (
	"sync"
	"testing"
	"time"
)

func TestTrackerAcquireReleaseAndWait(t *testing.T) {
	tr := NewTracker()
	if tr.Active() != 0 {
		t.Fatalf("空台账 Active=%d，期望 0", tr.Active())
	}
	rel1 := tr.Acquire("a")
	rel2 := tr.Acquire("b")
	if tr.Active() != 2 {
		t.Fatalf("两条在册 Active=%d，期望 2", tr.Active())
	}
	ids := tr.IDs()
	if len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("IDs=%v，期望 [a b] 有序", ids)
	}

	if tr.Wait(50 * time.Millisecond) {
		t.Fatal("连接未释放时 Wait 不应返回 true")
	}
	rel1()
	if tr.Active() != 1 {
		t.Fatalf("释放 a 后 Active=%d，期望 1", tr.Active())
	}
	// 幂等释放：重复调用不影响 WaitGroup。
	rel1()
	rel2()
	if !tr.Wait(time.Second) {
		t.Fatal("全部释放后 Wait 应返回 true")
	}
	if tr.Active() != 0 {
		t.Fatalf("全部释放后 Active=%d，期望 0", tr.Active())
	}
}

func TestTrackerWaitTimeoutWithHeldConnection(t *testing.T) {
	tr := NewTracker()
	release := tr.Acquire("long")
	defer release()
	start := time.Now()
	if tr.Wait(80 * time.Millisecond) {
		t.Fatal("长连接持有期间 Wait(80ms) 应超时返回 false")
	}
	if d := time.Since(start); d < 60*time.Millisecond {
		t.Fatalf("Wait 过早返回: %v", d)
	}
	if tr.Active() != 1 {
		t.Fatalf("超时后仍应在册 Active=1，实为 %d", tr.Active())
	}
}

func TestTrackerConcurrentAcquireRelease(t *testing.T) {
	tr := NewTracker()
	const n = 200
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := "c" + time.Duration(i).String()
			rel := tr.Acquire(id)
			time.Sleep(time.Millisecond)
			rel()
		}(i)
	}
	wg.Wait()
	if !tr.Wait(time.Second) {
		t.Fatal("并发 Acquire/Release 后台账应清零")
	}
}

// TestLegacyDrainCounterBlindToLongPoll 锁定事故根因：长轮询路径不调用
// Drain.Enter/Leave 时，旧在途计数在 T0 看到 0，Wait 立即报排空。
func TestLegacyDrainCounterBlindToLongPoll(t *testing.T) {
	d := &Drain{}
	// 模拟唯一的普通请求已在宣布前 Leave。
	ok := d.Enter()
	if !ok || d.Inflight() != 1 {
		t.Fatalf("普通请求 Enter 异常 ok=%v inflight=%d", ok, d.Inflight())
	}
	d.Leave()
	if d.Inflight() != 0 {
		t.Fatalf("普通请求结束后 inflight=%d，期望 0", d.Inflight())
	}
	// 长轮询连接建立，但不经过 Drain —— 计数毫无变化。
	_ = NewTracker() // 修复后的台账才看得见它
	if d.Inflight() != 0 {
		t.Fatalf("长轮询挂起期间旧计数 inflight=%d，期望仍为 0（盲区）", d.Inflight())
	}
	if !d.Wait(10 * time.Millisecond) {
		t.Fatal("零在途时 Drain.Wait 应立即返回 true（给出虚假的排空信号）")
	}
}
