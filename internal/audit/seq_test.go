package audit

import (
	"sync"
	"testing"
)

func TestEntitySeqPerDomain(t *testing.T) {
	s := NewEntitySeq()
	// 同一实体严格递增。
	for i, want := range []int64{1, 2, 3} {
		got, err := s.Next("order", "ORD-A")
		if err != nil || got != want {
			t.Fatalf("实体 A 第 %d 个号应为 %d，got=%d err=%v", i+1, want, got, err)
		}
	}
	// 不同实体各自从 1 开始，互不影响（不做全局单调）。
	got, err := s.Next("order", "ORD-B")
	if err != nil || got != 1 {
		t.Fatalf("实体 B 应从 1 开始，got=%d err=%v", got, err)
	}
	if h := s.High("order", "ORD-A"); h != 3 {
		t.Fatalf("A 水位应为 3，got=%d", h)
	}
	// 空坐标拒绝发号。
	if _, err := s.Next("", "X"); err == nil {
		t.Fatal("空 entityType 应报错")
	}
	if _, err := s.Next("order", ""); err == nil {
		t.Fatal("空 entityID 应报错")
	}
}

func TestEntitySeqConcurrent(t *testing.T) {
	s := NewEntitySeq()
	const goroutines = 32
	const per = 50
	total := goroutines * per
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines*per)
	seqCh := make(chan int64, total)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				n, err := s.Next("order", "ORD-HOT")
				if err != nil {
					errCh <- err
					return
				}
				seqCh <- n
			}
		}()
	}
	wg.Wait()
	close(errCh)
	close(seqCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	seen := map[int64]bool{}
	count := 0
	for n := range seqCh {
		count++
		if seen[n] {
			t.Fatalf("并发发号出现重号 %d", n)
		}
		seen[n] = true
	}
	if count != total || len(seen) != total {
		t.Fatalf("应发出 %d 个互不相同的序号，got count=%d unique=%d", total, count, len(seen))
	}
	if h := s.High("order", "ORD-HOT"); h != int64(total) {
		t.Fatalf("水位应为 %d，got=%d", total, h)
	}
}

func TestEntityLogTraceBySeq(t *testing.T) {
	l := NewEntityLog()
	// 故意按与 seq 相反的追加顺序构造：追加顺序即发号顺序，
	// Trace 必须按 Seq 排序返回。
	ids := []string{"EV-3", "EV-1", "EV-2"}
	for i, id := range ids {
		r := AuditRow{EventID: id, EntityType: "order", OrderID: "ORD-1", Action: "a"}
		stamped, err := l.Append(r)
		if err != nil {
			t.Fatal(err)
		}
		if stamped.Seq != int64(i+1) {
			t.Fatalf("第 %d 次追加应领 seq=%d", i+1, i+1)
		}
	}
	chain := l.Trace("order", "ORD-1")
	if len(chain) != 3 {
		t.Fatalf("链长度应为 3，got=%d", len(chain))
	}
	if chain[0].EventID != "EV-3" || chain[1].EventID != "EV-1" || chain[2].EventID != "EV-2" {
		t.Fatalf("Trace 应按 seq 升序：%s,%s,%s", chain[0].EventID, chain[1].EventID, chain[2].EventID)
	}
	if !ChainOrderOK(chain) {
		t.Fatal("链序号应通过严格递增校验")
	}
	if got := l.Trace("order", "NOT-EXIST"); len(got) != 0 {
		t.Fatalf("未知实体应返回空链，got=%d", len(got))
	}
	if l.ChainCount() != 1 || l.Len() != 3 {
		t.Fatalf("链数/行数不对：chains=%d rows=%d", l.ChainCount(), l.Len())
	}
}

func TestChainOrderOKAllowsHoles(t *testing.T) {
	chain := []AuditRow{{Seq: 1}, {Seq: 3}, {Seq: 4}} // 允许有洞
	if !ChainOrderOK(chain) {
		t.Fatal("序号有洞不应判错")
	}
	bad := []AuditRow{{Seq: 1}, {Seq: 1}, {Seq: 2}} // 重复
	if ChainOrderOK(bad) {
		t.Fatal("重复序号应判错")
	}
	bad2 := []AuditRow{{Seq: 2}, {Seq: 1}} // 逆序
	if ChainOrderOK(bad2) {
		t.Fatal("逆序应判错")
	}
}

func TestSortAll(t *testing.T) {
	rs := []AuditRow{
		{EntityType: "order", OrderID: "B", Seq: 2},
		{EntityType: "order", OrderID: "A", Seq: 1},
		{EntityType: "refund", OrderID: "A", Seq: 1},
		{EntityType: "order", OrderID: "A", Seq: 2},
	}
	SortAll(rs)
	want := []struct {
		et, id string
		seq    int64
	}{
		{"order", "A", 1}, {"order", "A", 2}, {"order", "B", 2}, {"refund", "A", 1},
	}
	for i, w := range want {
		if rs[i].EntityType != w.et || rs[i].OrderID != w.id || rs[i].Seq != w.seq {
			t.Fatalf("位置 %d 应为 %+v，got %s/%s/%d", i, w, rs[i].EntityType, rs[i].OrderID, rs[i].Seq)
		}
	}
}
