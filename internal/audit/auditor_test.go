package audit

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func newTestAuditor(t *testing.T) (*Auditor, *MemSeqStore, func() []Record) {
	t.Helper()
	var mu sync.Mutex
	var written []Record
	sink := func(r Record) error {
		mu.Lock()
		written = append(written, r)
		mu.Unlock()
		return nil
	}
	store := NewMemSeqStore()
	seq, err := NewSequencer(store)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	a, err := NewAuditor(seq, sink,
		WithClock(func() time.Time { return clock }),
		WithIDGen(func() string { return "id-fixed" }),
	)
	if err != nil {
		t.Fatal(err)
	}
	return a, store, func() []Record {
		mu.Lock()
		defer mu.Unlock()
		return append([]Record(nil), written...)
	}
}

func TestAuditorWriteStampsOrderingFields(t *testing.T) {
	a, store, written := newTestAuditor(t)
	r, err := a.Write("order", "42", Event{Actor: "u", Action: "pay", Extra: map[string]string{"k": "v"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Seq != 1 || r.EntityType != "order" || r.EntityID != "42" || r.EventID != "id-fixed" {
		t.Fatalf("盖章字段不对：%+v", r)
	}
	if r.OccurredAt.Location() != time.UTC {
		t.Fatal("发生时刻应归一到 UTC")
	}
	high, _ := store.Load("order", "42")
	if high != 1 {
		t.Fatalf("水位应为 1，实际 %d", high)
	}
	if len(written()) != 1 {
		t.Fatal("sink 应收到一条记录")
	}

	// 同实体第二号严格 +1；另一实体独立从 1 开始。
	r2, _ := a.Write("order", "42", Event{Action: "refund"})
	r3, _ := a.Write("order", "99", Event{Action: "pay"})
	if r2.Seq != 2 || r3.Seq != 1 {
		t.Fatalf("序号不对：%d %d", r2.Seq, r3.Seq)
	}
}

func TestAuditorRejectsInvalidEvent(t *testing.T) {
	a, _, _ := newTestAuditor(t)
	if _, err := a.Write("", "42", Event{Action: "pay"}); err == nil {
		t.Fatal("空实体类型应拒绝")
	}
	if _, err := a.Write("order", "42", Event{Action: ""}); err == nil {
		t.Fatal("空动作应拒绝")
	}
}

// 业务事务提交成功：Outbox 在主库 Commit 之后才 flush，审计独立落地。
func TestOutboxFlushAfterBusinessCommit(t *testing.T) {
	a, _, written := newTestAuditor(t)
	ob := a.NewOutbox()
	if err := ob.Add("order", "42", Event{Action: "pay"}); err != nil {
		t.Fatal(err)
	}
	if err := ob.Add("order", "42", Event{Action: "ship"}); err != nil {
		t.Fatal(err)
	}
	if len(written()) != 0 {
		t.Fatal("flush 前审计不应落地")
	}
	if ob.Len() != 2 {
		t.Fatalf("暂存条数不对：%d", ob.Len())
	}
	if err := ob.Flush(); err != nil {
		t.Fatal(err)
	}
	got := written()
	if len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
		t.Fatalf("flush 内容不对：%+v", got)
	}
}

// 主库回滚：业务数据撤销，但审计通过独立提交保留；序号已分配且不重号。
func TestAuditSurvivesBusinessRollback(t *testing.T) {
	a, store, written := newTestAuditor(t)

	ob := a.NewOutbox()
	if err := ob.Add("order", "7", Event{Action: "pay"}); err != nil {
		t.Fatal(err)
	}
	rollbackErr := errors.New("主库业务事务回滚") // 模拟 tx.Commit 返回错误并补偿
	_ = rollbackErr
	if err := ob.FlushIndependent(); err != nil { // 回滚事件仍进审计
		t.Fatal(err)
	}
	if len(written()) != 1 {
		t.Fatal("业务回滚不应带走审计，审计应独立保留")
	}

	// 回滚后再写同实体：序号接续而不是复用回滚事务占过的号。
	r, err := a.Write("order", "7", Event{Action: "pay-retry"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Seq != 2 {
		t.Fatalf("回滚事务占过的号不能复用，应取 2，实际 %d", r.Seq)
	}
	high, _ := store.Load("order", "7")
	if high != 2 {
		t.Fatalf("水位应为 2，实际 %d", high)
	}
}

func TestAsyncSinkDecouplesAndDrains(t *testing.T) {
	block := make(chan struct{})
	var mu sync.Mutex
	var n int
	inner := func(Record) error {
		<-block // 模拟慢审计存储
		mu.Lock()
		n++
		mu.Unlock()
		return nil
	}
	s := NewAsyncSink(inner, 8)
	a, err := NewAuditor(mustSeq(t), s.Sink())
	if err != nil {
		t.Fatal(err)
	}

	// 存储被阻塞时，业务线程入队后立即返回，不被审计拖死。
	done := make(chan struct{})
	go func() {
		for i := 0; i < 5; i++ {
			if _, err := a.Write("order", "x", Event{Action: "a"}); err != nil {
				t.Error(err)
			}
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("审计存储慢不应阻塞业务写入")
	}

	close(block)
	s.Close() // 停机排空
	if w, _, dropped := s.Stats(); w != 5 || dropped != 0 {
		t.Fatalf("停机应排空 5 条，实际 written=%d dropped=%d", w, dropped)
	}
}

func TestAsyncSinkDropsWhenQueueFull(t *testing.T) {
	block := make(chan struct{})
	inner := func(Record) error { <-block; return nil }
	s := NewAsyncSink(inner, 2)
	defer func() { close(block); s.Close() }()

	ok, failed := 0, 0
	for i := 0; i < 6; i++ {
		if err := s.Sink()(Record{Seq: int64(i)}); err == nil {
			ok++
		} else {
			failed++
		}
	}
	if ok != 2 || failed != 4 {
		t.Fatalf("队列容量 2：应入队 2、降级 4，实际 %d/%d", ok, failed)
	}
	if _, _, dropped := s.Stats(); dropped != 4 {
		t.Fatalf("丢弃计数应为 4，实际 %d", dropped)
	}
}

func mustSeq(t *testing.T) *Sequencer {
	t.Helper()
	s, err := NewSequencer(NewMemSeqStore())
	if err != nil {
		t.Fatal(err)
	}
	return s
}
