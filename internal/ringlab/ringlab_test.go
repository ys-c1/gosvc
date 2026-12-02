package ringlab

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gosvc/internal/idem"
)

func TestGroupSpec(t *testing.T) {
	gs := DefaultGroups()
	if len(gs) != 4 {
		t.Fatalf("应有四组，got %d", len(gs))
	}
	gotL := []int{}
	has2, has4 := false, false
	for _, g := range gs {
		gotL = append(gotL, g.Length)
		if g.Length == 2 {
			has2 = true
		}
		if g.Length == 4 {
			has4 = true
		}
		if g.Laps != g.Length {
			t.Fatalf("%s 圈数 %d != 环长 %d（圈数应等于环长）", g.ID, g.Laps, g.Length)
		}
		if g.Timeout != Timeout || g.TimeoutSec != 1.0 {
			t.Fatalf("%s 超时应为 1s，got %v / %v", g.ID, g.Timeout, g.TimeoutSec)
		}
		if g.Attempts != 2 || g.Beta != 2 {
			t.Fatalf("%s 口径错误 attempts=%d beta=%d", g.ID, g.Attempts, g.Beta)
		}
	}
	if !has2 || !has4 {
		t.Fatalf("四组必须包含题面示例环长 2 与 4，got %v", gotL)
	}
	if gotL[0] != 2 || gotL[1] != 3 || gotL[2] != 4 || gotL[3] != 5 {
		t.Fatalf("四组环长应为 [2 3 4 5]，got %v", gotL)
	}
}

func TestTheoryNumbers(t *testing.T) {
	want := map[int][3]int{ // L -> {perEdge, total, deltaTotal}
		2: {3, 6, 2},
		3: {7, 21, 12},
		4: {15, 60, 44},
		5: {31, 155, 130},
	}
	for _, g := range DefaultGroups() {
		th := TheoryFor(g)
		w := want[g.Length]
		if th.PerEdge[0] != w[0] || th.Total != w[1] || th.DeltaTotal != w[2] {
			t.Fatalf("L=%d 理论值错误: perEdge=%d total=%d delta=%d, want %v",
				g.Length, th.PerEdge[0], th.Total, th.DeltaTotal, w)
		}
		wantSeq := []int{}
		for j := 0; j < g.Laps; j++ {
			wantSeq = append(wantSeq, powInt(2, j))
		}
		if len(th.LapSequence) != len(wantSeq) {
			t.Fatalf("L=%d 圈序列长度错误", g.Length)
		}
		for j := range wantSeq {
			if th.LapSequence[j] != wantSeq[j] {
				t.Fatalf("L=%d 圈序列 %v != %v", g.Length, th.LapSequence, wantSeq)
			}
		}
	}
	if seq := NarrativeThreeLaps(); len(seq) == 3 && (seq[0] != 1 || seq[1] != 2 || seq[2] != 4) {
		t.Fatalf("三圈叙述校准序列应为 [1 2 4]，got %v", seq)
	}
}

func TestLedgerReconcilesAndTree(t *testing.T) {
	for _, g := range DefaultGroups() {
		recs := BuildUncutRecords(g)
		th := TheoryFor(g)
		if len(recs) != th.Total {
			t.Fatalf("%s 台账记录数 %d != 理论 %d", g.ID, len(recs), th.Total)
		}
		agg := Aggregate(recs)
		for i, e := range g.Ring.Edges {
			a := agg[g.ID+"|"+e.ID]
			if a == nil || a.Total != th.PerEdge[i] {
				t.Fatalf("%s 边 %s 聚合计数错误: %+v want %d", g.ID, e.ID, a, th.PerEdge[i])
			}
			for j := 0; j < g.Laps; j++ {
				if a.ByLap[j] != powInt(2, j) {
					t.Fatalf("%s %s 第 %d 圈计数 %d != %d", g.ID, e.ID, j, a.ByLap[j], powInt(2, j))
				}
			}
		}
		ok, detail := TreeIntegrity(recs)
		if !ok {
			t.Fatalf("%s 放大树完整性失败: %s", g.ID, detail)
		}
	}
}

func TestCutLedgerCounts(t *testing.T) {
	for _, g := range DefaultGroups() {
		recs := BuildCutRecords(g)
		async := g.Ring.AsyncableEdges()
		syncRows, asyncRows := 0, 0
		seenEnq := map[string]bool{}
		seenDel := map[string]bool{}
		for _, r := range recs {
			switch r.RecordKind {
			case KindCallAttempt:
				syncRows++
				if r.Lap != -1 {
					t.Fatalf("断后台账同步记录不应带圈次: %+v", r)
				}
			case KindAsyncEnqueued:
				asyncRows++
				seenEnq[r.Edge] = true
			case KindAsyncDelivered:
				asyncRows++
				seenDel[r.Edge] = true
			}
		}
		wantSync := (g.Length - len(async)) * Attempts
		wantAsync := len(async) * 2
		if syncRows != wantSync || asyncRows != wantAsync {
			t.Fatalf("%s 断后台账计数错误 sync=%d(want %d) async=%d(want %d)",
				g.ID, syncRows, wantSync, asyncRows, wantAsync)
		}
		for _, e := range async {
			if !seenEnq[e.ID] || !seenDel[e.ID] {
				t.Fatalf("%s 断边 %s 缺少 enqueued/delivered 记录", g.ID, e.ID)
			}
		}
	}
}

func TestCycleCutProof(t *testing.T) {
	for _, g := range DefaultGroups() {
		r := g.Ring
		if !HasCycle(r.Nodes, r.Edges) {
			t.Fatalf("%s 原环应判定有环", g.ID)
		}
		table := CycleBreakTable(r)
		for eid, still := range table {
			if still {
				t.Fatalf("%s 删除单条边 %s 后仍有环，与纯环消环证明矛盾", g.ID, eid)
			}
		}
		cutSet := map[string]bool{}
		for _, e := range r.AsyncableEdges() {
			cutSet[e.ID] = true
		}
		if len(cutSet) == 0 {
			t.Fatalf("%s 必须至少有一条可异步化边", g.ID)
		}
		if HasCycleAfterCutSet(r, cutSet) {
			t.Fatalf("%s 断开全部可异步化边后同步图仍有环", g.ID)
		}
		// 集合相等：CutSetIDs 与 AsyncableEdges 的 ID 集合内容一致。
		var asyncIDs []string
		for _, e := range r.AsyncableEdges() {
			asyncIDs = append(asyncIDs, e.ID)
		}
		if !sameStrings(r.CutSetIDs(), asyncIDs...) {
			t.Fatalf("%s 断边集合 != 可异步化边集合: %v vs %v",
				g.ID, r.CutSetIDs(), asyncIDs)
		}
	}
}

func TestSyncClientTimeoutAndRetry(t *testing.T) {
	e := NewRing(2).Edges[0]
	client := NewSyncClient(30*time.Millisecond, 2, SlowTransport(80*time.Millisecond), nil)
	start := time.Now()
	ars := client.Call(context.Background(), "TRACE-TEST", "G1", e, nil)
	elapsed := time.Since(start)
	if len(ars) != 2 {
		t.Fatalf("应有 2 次尝试，got %d", len(ars))
	}
	for _, a := range ars {
		if !a.Timeout {
			t.Fatalf("慢下游 80ms > 超时 30ms，第 %d 次应超时: %+v", a.Attempt, a)
		}
	}
	if elapsed < 55*time.Millisecond {
		t.Fatalf("两次超时重试实际耗时应约 60ms，got %v", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("测试超时重试耗时异常: %v", elapsed)
	}
}

func TestAsyncBusIdempotentDedup(t *testing.T) {
	store := idem.New(time.Minute)
	counter := NewEffectCounter()
	var (
		mu      sync.Mutex
		records []LinkRecord
	)
	sink := func(r LinkRecord) {
		mu.Lock()
		records = append(records, r)
		mu.Unlock()
	}
	bus := NewAsyncBus(1, 8, 1, 0, IdemEffectHandler(store, counter, sink), sink)
	ctx := context.Background()
	bus.Start(ctx, 1)
	key := "key-dup-1"
	for i := 0; i < 3; i++ {
		bus.Publish(AsyncEvent{TraceID: "T", GroupID: "G1", EdgeID: "e1", Key: key})
	}
	bus.Publish(AsyncEvent{TraceID: "T", GroupID: "G3", EdgeID: "e3", Key: "key-other"})
	bus.Close()
	eff := counter.Snapshot()
	if eff[key] != 1 || eff["key-other"] != 1 || len(eff) != 2 {
		t.Fatalf("幂等去重失败: %v", eff)
	}
	dup := 0
	mu.Lock()
	for _, r := range records {
		if r.RecordKind == KindAsyncDuplicate {
			dup++
		}
	}
	mu.Unlock()
	if dup != 2 { // 同键第 2、3 次投递均命中幂等表
		t.Fatalf("应有 2 条 async-duplicate 记录，got %d", dup)
	}
}

func TestAsyncBusRetryThenSuccess(t *testing.T) {
	var calls atomic.Int64
	bus := NewAsyncBus(1, 4, 3, 0, FlakyHandler(2, &calls), nil)
	bus.Start(context.Background(), 1)
	bus.Publish(AsyncEvent{TraceID: "T", GroupID: "RT", EdgeID: "eX", Key: "retry"})
	bus.Close()
	if calls.Load() != 3 {
		t.Fatalf("失败 2 次后第 3 次应成功，处理器调用 %d 次", calls.Load())
	}
	_, delivered, retries, failed := bus.Counters()
	if delivered != 1 || retries != 2 || failed != 0 {
		t.Fatalf("总线计数错误 delivered=%d retries=%d failed=%d", delivered, retries, failed)
	}
}

func TestRunAllPipelineAndChecks(t *testing.T) {
	dir := t.TempDir()
	res, err := RunAll(FastOptions(dir))
	if err != nil {
		t.Fatalf("RunAll 失败: %v", err)
	}
	if !res.AllPassed {
		for _, c := range res.Checks {
			if !c.Pass {
				t.Errorf("检查未通过 %s: %s", c.ID, c.Detail)
			}
		}
	}
	// 产物文件齐全且可回读。
	for _, name := range []string{"link-records.jsonl", "cut-records.jsonl", "groups.csv",
		"edge-counts.csv", "length-scan.csv", "realtime-check.json", "async-demo.json",
		"async-demo-records.jsonl", "reconciliation.json", "reconciliation.md"} {
		if !fileExists(dir + "/" + name) {
			t.Errorf("缺少产物 %s", name)
		}
	}
	recs, err := ReadJSONL(dir + "/link-records.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 242 { // 6+21+60+155
		t.Fatalf("主台账应为 242 行，got %d", len(recs))
	}
	if len(res.Deviations) != 14 { // 2+3+4+5 条边
		t.Fatalf("偏差行应为 14，got %d", len(res.Deviations))
	}
	if res.Realtime == nil || !res.Realtime.Passed {
		t.Fatalf("快速真实时钟抽检应通过: %+v", res.Realtime)
	}
	if res.AsyncDemo == nil || !res.AsyncDemo.Dedup.Passed || !res.AsyncDemo.Retry.Passed {
		t.Fatalf("异步总线演示应全部通过: %+v", res.AsyncDemo)
	}
}

func sameStrings(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
