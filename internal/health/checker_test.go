package health

import (
	"context"
	"testing"
	"time"
)

// blockingDep 模拟一个在 readyAt 时刻才“连上”的依赖检查：
// Ping 阻塞到连接时刻才返回 nil（与 deps.Dep.Ping 的行为同构）。
type blockingDep struct{ readyAt time.Time }

func (d *blockingDep) Ping() error {
	if w := time.Until(d.readyAt); w > 0 {
		time.Sleep(w)
	}
	return nil
}

// threeDeps 返回示例三项依赖，连接时刻相对 now 为 40/90/160ms。
func threeDeps() map[string]Check {
	now := time.Now()
	return map[string]Check{
		"mq":    (&blockingDep{readyAt: now.Add(40 * time.Millisecond)}).Ping,
		"cache": (&blockingDep{readyAt: now.Add(90 * time.Millisecond)}).Ping,
		"db":    (&blockingDep{readyAt: now.Add(160 * time.Millisecond)}).Ping,
	}
}

func TestFirstRoundUnknownBeforeCompletion(t *testing.T) {
	tr := NewTracker()
	ch := NewChecker(threeDeps(), 200*time.Millisecond, tr, WithInterval(5*time.Millisecond))
	if tr.State() != StateUnknown {
		t.Fatal("RunOnce 之前必须是 unknown")
	}
	// RunOnce 同步执行约 160ms；返回时首轮已完成。
	rep := ch.RunOnce()
	if rep.State != StateReady {
		t.Fatalf("200ms 超时下首轮三项均在窗口内连上，应 ready，实为 %s（%v）", rep.State, rep.Checks)
	}
	if tr.State() != StateReady {
		t.Fatalf("Tracker 应已推进到 ready，实为 %s", tr.State())
	}
}

func TestTimeout50ProducesTimeoutThenRecovers(t *testing.T) {
	tr := NewTracker()
	var firstRound RoundReport
	ch := NewChecker(threeDeps(), 50*time.Millisecond, tr,
		WithInterval(5*time.Millisecond),
		WithOnRound(func(r RoundReport) {
			if r.Round == 1 {
				firstRound = r
			}
		}),
	)

	// 首轮：mq(40ms) ok；cache(90)/db(160) 超过 50ms 超时 -> Unhealthy。
	r1 := ch.RunOnce()
	if r1.State != StateUnhealthy {
		t.Fatalf("50ms 超时首轮应 unhealthy，实为 %s %v", r1.State, r1.Checks)
	}
	if r1.Checks["mq"] != "ok" {
		t.Fatalf("mq 40ms 应在 50ms 内通过，明细=%v", r1.Checks)
	}
	if r1.Checks["cache"] != "timeout" || r1.Checks["db"] != "timeout" {
		t.Fatalf("cache/db 应超时，明细=%v", r1.Checks)
	}
	if firstRound.State != StateUnhealthy {
		t.Fatalf("回调收到的首轮报告应带 State=unhealthy，实为 %+v", firstRound)
	}

	// 周期循环 + RunUntilReady：依赖陆续连上后应自愈到 Ready。
	if !ch.RunUntilReady(context.Background(), 2*time.Second) {
		t.Fatalf("等待 Ready 超时，最终状态=%s", tr.State())
	}
	if st, last := tr.Snapshot(); st != StateReady || last == nil || last.State != StateReady ||
		last.Checks["db"] != "ok" {
		t.Fatalf("恢复后末轮应三项全 ok，实为 state=%s last=%+v", st, last)
	}
}

func TestTimeout200FirstRoundAllPass(t *testing.T) {
	tr := NewTracker()
	ch := NewChecker(threeDeps(), 200*time.Millisecond, tr, WithInterval(5*time.Millisecond))
	if !ch.RunUntilReady(context.Background(), 2*time.Second) {
		t.Fatal("200ms 超时下应很快 Ready")
	}
	// RunUntilReady 在首轮 Ready 后即返回（interval 5ms 内 ctx 取消），
	// Tracker 保存的最近一轮就是首轮。
	st, last := tr.Snapshot()
	if st != StateReady || last == nil || last.Round != 1 || last.State != StateReady {
		t.Fatalf("200ms 超时首轮就应全过：state=%s last=%+v", st, last)
	}
	for name, v := range last.Checks {
		if v != "ok" {
			t.Fatalf("200ms 下 %s 应 ok，实为 %s", name, v)
		}
	}
}

func TestStartStopsOnContext(t *testing.T) {
	tr := NewTracker()
	ch := NewChecker(map[string]Check{"x": func() error { return nil }}, 10*time.Millisecond, tr,
		WithInterval(time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { ch.Start(ctx); close(done) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("ctx 取消后 Checker.Start 应退出")
	}
}
