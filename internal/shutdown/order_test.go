package shutdown

import (
	"errors"
	"sync"
	"testing"
	"time"

	"gosvc/internal/health"
)

// fakeListener 记录 Close 被调用的时刻与当时台账/计数状态。
type fakeListener struct {
	mu         sync.Mutex
	closed     bool
	closeAt    time.Time
	activeAt   int
	inflightAt int
	closeErr   error
}

func (l *fakeListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	l.closeAt = time.Now()
	return l.closeErr
}

func (l *fakeListener) snapshot() (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed, l.closeAt
}

func TestCloseListenerThenDrainOrder(t *testing.T) {
	tr := health.NewTracker()
	rel := tr.Acquire("long-poll-1")
	defer rel()

	ln := &fakeListener{}
	announced := make(chan struct{})
	announce := func() { close(announced) }

	// 台账里有一条长连接，Wait 会阻塞；在 Wait 期间释放它。
	go func() {
		<-announced
		time.Sleep(60 * time.Millisecond)
		ln.mu.Lock()
		ln.activeAt = tr.Active() // 关监听发生时连接仍在册
		ln.mu.Unlock()
		rel()
	}()

	r := CloseListenerThenDrain(announce, ln, tr, 2*time.Second)
	if r.Order != OrderCloseFirst {
		t.Fatalf("order=%s", r.Order)
	}
	closed, closeAt := ln.snapshot()
	if !closed {
		t.Fatal("监听应被关闭")
	}
	if r.AnnouncedAt.After(closeAt) {
		t.Fatal("宣布必须不晚于关监听")
	}
	if !closeAt.Before(r.DrainEndedAt) {
		t.Fatalf("关监听(%v) 应早于排空结束(%v)", closeAt, r.DrainEndedAt)
	}
	if !r.Drained || r.TrackedRemaining != 0 {
		t.Fatalf("连接释放后排空应完成 drained=%v remaining=%d", r.Drained, r.TrackedRemaining)
	}
	ln.mu.Lock()
	activeAt := ln.activeAt
	ln.mu.Unlock()
	if activeAt != 1 {
		t.Fatalf("关监听瞬间在册连接数=%d，期望 1（连接集合在关监听时被冻结但仍需排空）", activeAt)
	}
}

func TestCloseListenerThenDrainTimeoutLeavesRemaining(t *testing.T) {
	tr := health.NewTracker()
	rel := tr.Acquire("slow")
	defer rel()
	ln := &fakeListener{}
	r := CloseListenerThenDrain(nil, ln, tr, 60*time.Millisecond)
	if r.Drained {
		t.Fatal("长连接未释放时 Wait 应超时")
	}
	if r.TrackedRemaining != 1 {
		t.Fatalf("超时后剩余=%d，期望 1", r.TrackedRemaining)
	}
	if closed, _ := ln.snapshot(); !closed {
		t.Fatal("即使排空超时，监听也必须已经关闭")
	}
}

func TestDrainCounterThenCloseListenerUsesLegacyCounter(t *testing.T) {
	d := &health.Drain{}
	if !d.Enter() {
		t.Fatal("Enter 应成功")
	}
	ln := &fakeListener{}
	announced := make(chan struct{})
	go func() {
		<-announced
		time.Sleep(50 * time.Millisecond)
		d.Leave() // 普通请求结束，旧计数清零，Wait 返回
	}()
	r := DrainCounterThenCloseListener(d, func() { close(announced) }, ln, 2*time.Second)
	if r.Order != OrderDrainFirst {
		t.Fatalf("order=%s", r.Order)
	}
	if !r.Drained {
		t.Fatal("普通请求 Leave 后计数排空应成功")
	}
	if r.CounterInflight != 0 {
		t.Fatalf("CounterInflight=%d，期望 0", r.CounterInflight)
	}
	closed, closeAt := ln.snapshot()
	if !closed {
		t.Fatal("反序流程结束时也应关闭监听")
	}
	if r.DrainStartedAt.After(closeAt) {
		t.Fatal("反序：排空窗口开始应早于关监听")
	}
}

func TestListenerCloseErrorRecorded(t *testing.T) {
	ln := &fakeListener{closeErr: errors.New("already closed")}
	tr := health.NewTracker()
	r := CloseListenerThenDrain(nil, ln, tr, 10*time.Millisecond)
	if r.ListenerCloseErr == "" {
		t.Fatal("Close 错误应被记录到 Result")
	}
}
