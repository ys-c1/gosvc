package drainlab

import (
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestLockedFourGroupCounts(t *testing.T) {
	sc := DefaultScenario()
	if len(sc.Groups) != 4 {
		t.Fatalf("应有四组，实为 %d", len(sc.Groups))
	}
	var buggy, capCuts, boundCuts []int
	for _, g := range sc.Groups {
		b := ReplayBuggy(sc, g)
		bc := CountOutcomes(b)
		buggy = append(buggy, bc[OutcomeCut])

		c := ReplayCorrect(sc, g, g.CapMS, PolicyCorrectCap)
		capCuts = append(capCuts, CountOutcomes(c)[OutcomeCut])

		bd := ReplayCorrectWithDerivedBound(sc, g, 0)
		boundCuts = append(boundCuts, CountOutcomes(bd)[OutcomeCut])

		// 解析路径必须与事件路径集合一致。
		an := AnalyticBuggyCutIDs(sc.Rows, g.PollMS, g.CapMS)
		ev := CutIDs(b)
		if !sameStrings(an, ev) {
			t.Errorf("%s 反序解析集合 %v 与事件集合 %v 不一致", g.ID, an, ev)
		}
		anC := AnalyticCorrectCutIDs(sc.Rows, g.PollMS, g.CapMS)
		evC := CutIDs(c)
		if !sameStrings(anC, evC) {
			t.Errorf("%s 正序解析集合 %v 与事件集合 %v 不一致", g.ID, anC, evC)
		}
	}
	if !intSliceEqual(buggy, ExpectedBuggyCuts) {
		t.Fatalf("反序漏接 %v，期望 %v", buggy, ExpectedBuggyCuts)
	}
	if !intSliceEqual(capCuts, ExpectedCorrectCapCuts) {
		t.Fatalf("正序同上限漏接 %v，期望 %v", capCuts, ExpectedCorrectCapCuts)
	}
	if !intSliceEqual(boundCuts, ExpectedBoundCuts) {
		t.Fatalf("反解上限漏接 %v，期望 %v", boundCuts, ExpectedBoundCuts)
	}
}

func TestAnchorRowsReproduceStory(t *testing.T) {
	sc := DefaultScenario()
	byID := map[string]Row{}
	for _, r := range sc.Rows {
		byID[r.ID] = r
	}
	o := byID["REQ-001"]
	if o.StoryMS != 9000 || o.HoldMS != 3 || o.Kind != KindOrdinary {
		t.Fatalf("锚点普通请求异常: %+v", o)
	}
	if o.StoryMS+o.HoldMS != 9003 {
		t.Fatal("REQ-001 应在故事时钟 9003ms（第九秒零三）回包")
	}
	l4 := byID["LP-04"]
	if l4.StoryMS != 9060 || l4.OffsetMS != 10 {
		t.Fatalf("LP-04 应为 9.060s/T0+10ms，实为 %+v", l4)
	}
	// 9.06 的锚点请求在 G1（D=5s）反序回放中必须被记为 cut（宣布后接入且 P>D）。
	g1 := sc.Groups[0]
	recs := ReplayBuggy(sc, g1)
	for _, r := range recs {
		if r.ID == "LP-04" {
			if r.Outcome != OutcomeCut {
				t.Fatalf("LP-04 在 G1 反序下应为 cut，实为 %s（%s）", r.Outcome, r.CutReason)
			}
			return
		}
	}
	t.Fatal("记录中找不到 LP-04")
}

func TestBoundaryConventions(t *testing.T) {
	// 构造极简台账验证同刻约定。
	rows := []Row{
		{ID: "a", OffsetMS: 0, Kind: KindLong},    // T0 瞬间
		{ID: "b", OffsetMS: 5000, Kind: KindLong}, // 恰在 D=5000 截止
		{ID: "c", OffsetMS: 5001, Kind: KindLong}, // 截止后
	}
	g := Group{ID: "T", PollMS: 30000, CapMS: 5000}
	recs := ReplayBuggy(Scenario{Rows: rows}, g)
	out := map[string]Outcome{}
	for _, r := range recs {
		out[r.ID] = r.Outcome
	}
	if out["a"] != OutcomeCut { // a=0: e=30000>5000 cut
		t.Errorf("a 期望 cut，实 %s", out["a"])
	}
	if out["b"] != OutcomeCut { // a==C 按接受处理，e=35000>C cut
		t.Errorf("b(a==C) 期望 cut（同刻到达先于关断），实 %s", out["b"])
	}
	if out["c"] != OutcomeRefused { // a>C
		t.Errorf("c 期望 refused，实 %s", out["c"])
	}

	// e==C 的完成行应 served：P=5000, a=0 → e=5000==C。
	rows2 := []Row{{ID: "d", OffsetMS: 0, Kind: KindLong}}
	g2 := Group{ID: "T2", PollMS: 5000, CapMS: 5000}
	if got := ReplayBuggy(Scenario{Rows: rows2}, g2)[0].Outcome; got != OutcomeServed {
		t.Errorf("e==C 期望 served，实 %s", got)
	}

	// 正序：a==0 一律 refused_fast。
	corr := ReplayCorrect(Scenario{Rows: rows}, g, 5000, PolicyCorrectCap)
	for _, r := range corr {
		if r.ID == "a" && r.Outcome != OutcomeRefusedFast {
			t.Errorf("正序 a==0 期望 refused_fast，实 %s", r.Outcome)
		}
	}
}

func TestAnalyticAndSimAgreeOnRandomLedgers(t *testing.T) {
	rng := rand.New(rand.NewSource(20261202))
	for trial := 0; trial < 500; trial++ {
		n := 1 + rng.Intn(12)
		rows := make([]Row, n)
		for i := range rows {
			rows[i] = Row{
				ID:       "R",
				OffsetMS: int64(rng.Intn(60_001) - 30_000), // -30s..+30s
				Kind:     KindLong,
			}
			rows[i].ID = "R" + string(rune('A'+i))
		}
		poll := []int64{1000, 5000, 30_000, 600_000}[rng.Intn(4)]
		cap := []int64{1000, 5000, 30_000}[rng.Intn(3)]
		g := Group{ID: "rand", PollMS: poll, CapMS: cap}

		buggyIDs := CutIDs(ReplayBuggy(Scenario{Rows: rows}, g))
		anBuggy := AnalyticBuggyCutIDs(rows, poll, cap)
		if !sameStrings(buggyIDs, anBuggy) {
			t.Fatalf("trial %d buggy 不一致: sim=%v analytic=%v rows=%+v P=%d D=%d",
				trial, buggyIDs, anBuggy, rows, poll, cap)
		}
		corrIDs := CutIDs(ReplayCorrect(Scenario{Rows: rows}, g, cap, PolicyCorrectCap))
		anCorr := AnalyticCorrectCutIDs(rows, poll, cap)
		if !sameStrings(corrIDs, anCorr) {
			t.Fatalf("trial %d correct 不一致: sim=%v analytic=%v", trial, corrIDs, anCorr)
		}
	}
}

func TestFleetBoundMaxNotAverage(t *testing.T) {
	fleets := DefaultFleets()
	if len(fleets) != 2 {
		t.Fatalf("舰队数=%d", len(fleets))
	}
	a := EvaluateFleetRule(fleets[0], "average-poll")
	m := EvaluateFleetRule(fleets[0], "max-poll")
	if a.CutCount != 1 || m.CutCount != 0 {
		t.Fatalf("F-A 平均规则漏 %d（期望1），最大规则漏 %d（期望0）", a.CutCount, m.CutCount)
	}
	if AvgMS(fleets[0].Durations) != 87_000 {
		t.Fatalf("F-A 平均=%.0fms，期望 87000", AvgMS(fleets[0].Durations))
	}
	b := EvaluateFleetRule(fleets[1], "average-poll")
	if b.CutCount != 2 {
		t.Fatalf("F-B 平均规则漏 %d，期望 2", b.CutCount)
	}
	if SafeBoundMS(600_000, 50) != 600_050 {
		t.Fatal("SafeBoundMS 应为 P_max+slack")
	}
}

func TestRunWritesArtifactsAndAllClaimsPass(t *testing.T) {
	dir := t.TempDir()
	rec, err := Run(dir, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !rec.AllPassed {
		for _, c := range rec.Claims {
			if !c.Pass {
				t.Errorf("声明未过: %s — %s", c.ID, c.Detail)
			}
		}
	}
	for _, name := range []string{GatewayRecordFile, GatewayCSVFile, GroupsCSVFile, "reconciliation.json", "reconciliation.md"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("产物缺失 %s: %v", name, err)
		}
	}
	rb, err := ReadGatewayRecords(filepath.Join(dir, GatewayRecordFile))
	if err != nil {
		t.Fatalf("回读网关记录: %v", err)
	}
	if len(rb) != 40 {
		t.Fatalf("网关记录行数=%d，期望 40（4组×10行）", len(rb))
	}
}
