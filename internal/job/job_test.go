package job

import (
	"context"
	"errors"
	"testing"
	"time"

	"gosvc/internal/health"
)

func newRunner(t *testing.T) (*Runner, *health.Drain) {
	t.Helper()
	d, _ := health.NewDrain()
	return NewRunner(d), d
}

// waitCompleted 轮询任务自然结束，不触发停机信号，返回结束时刻快照。
func waitCompleted(t *testing.T, r *Runner, name string) Stats {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if ptr := r.Result(name); ptr != nil {
			s := ptr.Snapshot()
			if s.Completed || s.Err != nil {
				return s
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("任务 %s 未在时限内结束", name)
	return Stats{}
}

func TestSubmitRunsAllBatches(t *testing.T) {
	r, d := newRunner(t)
	var commits int
	var batches []Batch
	for i := 0; i < 3; i++ {
		batches = append(batches, Batch{
			Do:   func(context.Context) error { commits++; return nil },
			Undo: nil,
		})
	}
	res, ok := r.Submit("import-ok", batches)
	if !ok {
		t.Fatal("停机前应接受任务")
	}
	snap := waitCompleted(t, r, "import-ok")
	if drained, _ := d.Shutdown(time.Second); !drained {
		t.Fatal("任务自然结束后停机应完整排空")
	}
	if !snap.Completed || snap.Committed != 3 || commits != 3 {
		t.Fatalf("三批应完整提交：%+v commits=%d", snap, commits)
	}
	if r.Result("import-ok") != res {
		t.Fatal("应能按名查询结果指针")
	}
}

func TestShutdownStopsAtBatchBoundaryAndRollsBack(t *testing.T) {
	r, d := newRunner(t)
	gate := make(chan struct{})
	var undone int
	batches := []Batch{
		{Do: func(context.Context) error { return nil }, Undo: func() error { undone++; return nil }},
		{Do: func(context.Context) error { return nil }, Undo: func() error { undone++; return nil }},
		{
			Do: func(ctx context.Context) error {
				<-gate // 第三批挂住，等停机信号
				return ctx.Err()
			},
			Undo: func() error { undone++; return nil },
		},
	}
	res, ok := r.Submit("import-half", batches)
	if !ok {
		t.Fatal("任务应被接受")
	}
	// 等前两批提交
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if s := res.Snapshot(); s.Committed == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	d.StopAccepting() // 发取消信号
	close(gate)

	drained, _ := d.Wait(time.Second)
	if !drained {
		t.Fatal("任务在批次边界收尾后应排空")
	}
	snap := res.Snapshot()
	if snap.Completed {
		t.Fatal("被打断的任务不能标记为完成")
	}
	if !errors.Is(snap.Err, context.Canceled) {
		t.Fatalf("应记录取消原因，实为 %v", snap.Err)
	}
	// 前两批必须逆序补偿，不能留半批数据。
	if undone != 2 || snap.RolledBack != 2 || snap.Committed != 0 {
		t.Fatalf("半批必须回滚干净：undone=%d snap=%+v", undone, snap)
	}
}

func TestBatchFailureRollsBackCommitted(t *testing.T) {
	r, d := newRunner(t)
	var undone int
	boom := errors.New("batch boom")
	batches := []Batch{
		{Do: func(context.Context) error { return nil }, Undo: func() error { undone++; return nil }},
		{Do: func(context.Context) error { return boom }, Undo: nil},
	}
	r.Submit("import-fail", batches)
	snap := waitCompleted(t, r, "import-fail")
	if drained, _ := d.Shutdown(time.Second); !drained {
		t.Fatal("失败回滚后任务应结束并可排空")
	}
	if snap.Completed || !errors.Is(snap.Err, boom) {
		t.Fatalf("应记录失败且未完成：%+v", snap)
	}
	if undone != 1 || snap.RolledBack != 1 {
		t.Fatalf("第一批应被补偿：undone=%d snap=%+v", undone, snap)
	}
}

func TestSubmitRejectedWhileDraining(t *testing.T) {
	r, d := newRunner(t)
	d.StopAccepting()
	if res, ok := r.Submit("late", []Batch{{Do: func(context.Context) error { return nil }}}); ok || res != nil {
		t.Fatal("停机中必须拒绝新任务，避免新半批")
	}
}

func TestHungTaskBoundedByHardCap(t *testing.T) {
	r, d := newRunner(t)
	block := make(chan struct{})
	r.Submit("hung", []Batch{{
		Do: func(context.Context) error { <-block; return nil }, // 真卡死：不检查 ctx、永不返回
	}})
	// 等任务确实登记并进入批次（goroutine 被调度）再停机，避免 Shutdown 抢跑。
	ready := time.Now().Add(time.Second)
	for time.Now().Before(ready) && d.TaskCount() == 0 {
		time.Sleep(time.Millisecond)
	}
	if d.TaskCount() != 1 {
		t.Fatal("卡死任务应已登记")
	}
	time.Sleep(10 * time.Millisecond)
	start := time.Now()
	drained, rem := d.Shutdown(30 * time.Millisecond)
	if time.Since(start) > 150*time.Millisecond {
		t.Fatal("硬上限必须兜住卡死任务")
	}
	if drained || rem.Tasks != 1 {
		t.Fatalf("卡死任务应触顶并计入 remaining：drained=%v rem=%+v", drained, rem)
	}
	close(block) // 测试结束放行，避免 goroutine 泄漏
}
