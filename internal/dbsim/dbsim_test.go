package dbsim

import (
	"context"
	"testing"
	"time"
)

func TestPoolBlocksWhenFull(t *testing.T) {
	p := NewPool("p", 1)
	if _, ok := p.Acquire(context.Background(), time.Second); !ok {
		t.Fatal("首次获取应成功")
	}
	wait, ok := p.Acquire(context.Background(), 50*time.Millisecond)
	if ok {
		t.Fatal("池满时应获取失败")
	}
	if wait < 45*time.Millisecond {
		t.Fatalf("等待应接近上限，实为 %v", wait)
	}
	p.Release()
	if _, ok := p.Acquire(context.Background(), time.Second); !ok {
		t.Fatal("释放后应能获取")
	}
}

func TestRuleSetCoversAllTypes(t *testing.T) {
	for _, split := range []bool{false, true} {
		rules := Rules(split)
		if len(rules) != len(AllTypes()) {
			t.Fatalf("规则数应等于查询类型数：%d != %d", len(rules), len(AllTypes()))
		}
		seen := map[QueryType]bool{}
		for _, r := range rules {
			if seen[r.Type] {
				t.Fatalf("类型 %v 有重复规则", r.Type)
			}
			seen[r.Type] = true
		}
	}
	if Route(Rules(true), QTReport) != Replica {
		t.Fatal("分离模式下报表应走只读库")
	}
	if Route(Rules(true), QTWrite) != Primary || Route(Rules(true), QTTxRead) != Primary {
		t.Fatal("写与事务内读应走主库")
	}
	if Route(Rules(false), QTReport) != Primary {
		t.Fatal("现状下报表走主库")
	}
}

func TestReplicaLagDelaysVisibility(t *testing.T) {
	s := NewVersionStore(60 * time.Millisecond)
	s.Commit(time.Now())
	if s.Visible() != 0 {
		t.Fatal("延迟窗口内副本不应可见")
	}
	if s.LagBehind(s.Latest()) != 0 {
		t.Fatal("读主库最新版本应无数据延迟")
	}
	time.Sleep(90 * time.Millisecond)
	if s.Visible() != 1 {
		t.Fatalf("延迟后应可见版本 1，实为 %d", s.Visible())
	}
}

func TestSplitFreesWriteConnections(t *testing.T) {
	base := Params{
		PoolSize: 10, ReportConc: 60, ReportHold: 200 * time.Millisecond,
		WriteHold: 10 * time.Millisecond, Lag: 100 * time.Millisecond,
		WriteDeadline: 2 * time.Second, WriteShare: 0.3,
		Duration: 1500 * time.Millisecond, Window: 250 * time.Millisecond,
		Bucket: 100 * time.Millisecond, Seed: 7,
	}
	noSplit := Run(base)
	p2 := base
	p2.Split = true
	split := Run(p2)

	if noSplit.WriteWaitAvg < 100*time.Millisecond {
		t.Fatalf("未分离时写应明显排队，平均等待实为 %v", noSplit.WriteWaitAvg)
	}
	if split.WriteWaitAvg >= noSplit.WriteWaitAvg {
		t.Fatalf("读写分离应降低写等待：分离前 %v，分离后 %v", noSplit.WriteWaitAvg, split.WriteWaitAvg)
	}
	if noSplit.StalenessAvg != 0 {
		t.Fatalf("未分离时报表读主库应无数据延迟，实为 %v", noSplit.StalenessAvg)
	}
	if split.StalenessAvg < 50*time.Millisecond {
		t.Fatalf("分离后报表应读到延迟数据，平均延迟实为 %v", split.StalenessAvg)
	}
}
