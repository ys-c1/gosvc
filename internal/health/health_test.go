package health

import (
	"testing"
	"time"
)

func newTestDrain(t *testing.T) *Drain {
	t.Helper()
	d, _ := NewDrain()
	d.poll = time.Millisecond
	return d
}

func TestDrainWaitsForBackgroundTasks(t *testing.T) {
	d := newTestDrain(t)

	// 一个后台任务登记后未结束：只等请求排空会误判完成。
	h, _ := d.RegisterTask("import-1")
	if !d.Enter() {
		t.Fatal("停机前请求应可进入")
	}
	d.Leave()

	if got := d.TaskCount(); got != 1 {
		t.Fatalf("在跑任务数应为 1，实为 %d", got)
	}
	if ok, rem := d.Wait(20 * time.Millisecond); ok || rem.Tasks != 1 {
		t.Fatalf("任务未结束时不应排空完成：ok=%v rem=%+v", ok, rem)
	}

	h.Done()
	if ok, _ := d.Wait(20 * time.Millisecond); !ok {
		t.Fatal("任务结束后应完整排空")
	}
}

func TestStopAcceptingRejectsNewWorkAndCancelsTasks(t *testing.T) {
	d := newTestDrain(t)
	h, ctx := d.RegisterTask("import-2")
	if h == nil || ctx == nil {
		t.Fatal("停机前登记应成功")
	}
	if !d.StopAccepting() {
		t.Fatal("首次进入停机应返回 true")
	}
	if d.StopAccepting() {
		t.Fatal("重复进入停机应返回 false")
	}
	if d.Enter() {
		t.Fatal("停机中请求应被拒绝")
	}
	if h2, _ := d.RegisterTask("import-x"); h2 != nil {
		t.Fatal("停机中不应再登记新任务")
	}
	select {
	case <-ctx.Done():
	case <-time.After(50 * time.Millisecond):
		t.Fatal("停机信号必须取消已登记任务的 ctx")
	}
	h.Done()
}

func TestHardCapKillsHungTask(t *testing.T) {
	d := newTestDrain(t)
	// 卡死任务：登记但永不 Done、不响应取消。
	d.RegisterTask("hung-import")
	start := time.Now()
	ok, rem := d.Shutdown(30 * time.Millisecond)
	elapsed := time.Since(start)

	if ok {
		t.Fatal("卡死任务下不应排空完成")
	}
	if rem.Tasks != 1 {
		t.Fatalf("触顶时应剩 1 个任务，实为 %d", rem.Tasks)
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("硬上限未生效，实际等了 %v", elapsed)
	}
}

func TestShutdownCompletesWhenTasksFinishInTime(t *testing.T) {
	d := newTestDrain(t)
	h, _ := d.RegisterTask("fast-import")
	go func() {
		time.Sleep(10 * time.Millisecond)
		h.Done()
	}()
	ok, rem := d.Shutdown(time.Second)
	if !ok || rem.Tasks != 0 || rem.Requests != 0 {
		t.Fatalf("时限内完成应完整排空：ok=%v rem=%+v", ok, rem)
	}
}

func TestWaitZeroTimeoutIsSnapshot(t *testing.T) {
	d := newTestDrain(t)
	_, _ = d.RegisterTask("snap")
	ok, rem := d.Wait(0)
	if ok || rem.Tasks != 1 {
		t.Fatalf("零超时应只取当前快照：ok=%v rem=%+v", ok, rem)
	}
}
