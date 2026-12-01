package probeaudit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dataDir(t *testing.T) string {
	t.Helper()
	// go test 的工作目录是包目录 internal/probeaudit。
	dir := filepath.Join("..", "..", "analysis", "data")
	if _, _, err := LoadInputs(dir); err != nil {
		t.Fatalf("真实数据目录加载失败 %s: %v", dir, err)
	}
	return dir
}

func runReal(t *testing.T) (*Scenario, *ReleaseLedger, *AuditResult, *ReconcileReport) {
	t.Helper()
	sc, led, err := LoadInputs(dataDir(t))
	if err != nil {
		t.Fatal(err)
	}
	res := Run(sc, led, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
	rep := Reconcile(sc, led, res)
	return sc, led, res, rep
}

// TestFourGroupsHeadlineNumbers 把四组的关键数字锁死，报告与 Python 复核都必须与此一致。
func TestFourGroupsHeadlineNumbers(t *testing.T) {
	_, _, res, rep := runReal(t)
	if !rep.Reconciled {
		t.Fatalf("核对应通过：%v", rep.Errors)
	}
	want := map[string]struct {
		periodMS                int64
		rho                     float64
		quota                   int
		j1Cand, j1Mis, j1Hold   int
		misRatio                float64
		devPP                   float64
		j2Cand, j2Admit, j2Hold int
		drainMatched            int
	}{
		"P5":  {5000, 0.4, 12, 24, 12, 12, 0.5, 10.0, 24, 12, 12, 24},
		"P10": {10000, 0.2, 9, 19, 9, 10, 0.375, 17.5, 24, 9, 15, 24},
		"P20": {20000, 0.1, 4, 0, 0, 0, 0.0, -10.0, 24, 4, 20, 24},
		"P30": {30000, 2.0 / 30.0, 3, 0, 0, 0, 0.0, -6.67, 24, 3, 21, 24},
	}
	if len(res.Groups) != 4 {
		t.Fatalf("应有四组，实为 %d", len(res.Groups))
	}
	for _, g := range res.Groups {
		w, ok := want[g.GroupID]
		if !ok {
			t.Fatalf("意外组 %s", g.GroupID)
		}
		if g.PeriodMS != w.periodMS || g.GuardQuota != w.quota {
			t.Errorf("%s 周期/配额 = %d/%d，want %d/%d", g.GroupID, g.PeriodMS, g.GuardQuota, w.periodMS, w.quota)
		}
		if !approx6(g.Rho, w.rho) {
			t.Errorf("%s rho=%.6f want %.6f", g.GroupID, g.Rho, w.rho)
		}
		if g.J1CandidateTransitions != w.j1Cand || g.J1AdmittedMisremoved != w.j1Mis || g.J1GuardHeld != w.j1Hold {
			t.Errorf("%s J1 候选/误摘/暂扣 = %d/%d/%d，want %d/%d/%d",
				g.GroupID, g.J1CandidateTransitions, g.J1AdmittedMisremoved, g.J1GuardHeld,
				w.j1Cand, w.j1Mis, w.j1Hold)
		}
		if !approx6(g.MisremoveRatio, w.misRatio) {
			t.Errorf("%s 误摘比例=%.4f want %.4f", g.GroupID, g.MisremoveRatio, w.misRatio)
		}
		if !approx2(g.TimingDeviationPP, w.devPP) {
			t.Errorf("%s 占比偏差=%.2fpp want %.2fpp", g.GroupID, g.TimingDeviationPP, w.devPP)
		}
		if g.J2CandidateTransitions != w.j2Cand || g.J2AdmittedCorrect != w.j2Admit || g.J2GuardHeld != w.j2Hold {
			t.Errorf("%s J2 候选/放行/暂扣 = %d/%d/%d，want %d/%d/%d",
				g.GroupID, g.J2CandidateTransitions, g.J2AdmittedCorrect, g.J2GuardHeld,
				w.j2Cand, w.j2Admit, w.j2Hold)
		}
		// 每组 24 条发布摘除事件，且 J1 明细条数与候选数一致。
		if g.ReleaseDrainEvents != 24 {
			t.Errorf("%s release_drain 事件=%d want 24", g.GroupID, g.ReleaseDrainEvents)
		}
		if len(g.J1Slots) != w.j1Cand || len(g.J2Slots) != w.j2Cand {
			t.Errorf("%s 明细条数 J1=%d J2=%d，want %d/%d", g.GroupID, len(g.J1Slots), len(g.J2Slots), w.j1Cand, w.j2Cand)
		}
	}
	for _, r := range rep.Groups {
		if r.Drain.Matched != 24 || len(r.Drain.UnmatchedLedgerDrains) != 0 || len(r.Drain.UnmatchedSimDrains) != 0 {
			t.Errorf("%s 台账匹配异常：%+v", r.GroupID, r.Drain)
		}
		if r.FlaggedMisGT1 != (r.MisremoveJitter > 1) {
			t.Errorf("%s FlaggedMisGT1 与计数不一致", r.GroupID)
		}
	}
	// 题面要求：误摘超一个的组必须是 P5 与 P10。
	var flagged []string
	for _, r := range rep.Groups {
		if r.FlaggedMisGT1 {
			flagged = append(flagged, r.GroupID)
		}
	}
	if len(flagged) != 2 || flagged[0] != "P5" || flagged[1] != "P10" {
		t.Fatalf("误摘>1 的组应为 [P5 P10]，实为 %v", flagged)
	}
}

func TestDeterministicRuns(t *testing.T) {
	sc, led, _, _ := runReal(t)
	r1 := Run(sc, led, time.Now())
	r2 := Run(sc, led, time.Now())
	b1, _ := json.Marshal(r1.Groups)
	b2, _ := json.Marshal(r2.Groups)
	if string(b1) != string(b2) {
		t.Fatal("相同输入两次回放的 Groups JSON 必须完全一致")
	}
	if len(r1.Outcomes) == 0 {
		t.Fatal("应产生探针原始结果")
	}
}

// TestReconcileCatchesMissingLedgerEntry 堵住「缺一条台账仍报一致」的分支。
func TestReconcileCatchesMissingLedgerEntry(t *testing.T) {
	sc, led, res, _ := runReal(t)
	tampered := *led
	tampered.DrainEvents = append([]LedgerDrain{}, led.DrainEvents[:len(led.DrainEvents)-1]...)
	rep := Reconcile(sc, &tampered, res)
	if rep.Reconciled {
		t.Fatal("删掉一条台账 drain 后核对必须失败")
	}
	found := false
	for _, e := range rep.Errors {
		if strings.Contains(e, "台账不匹配") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应报台账不匹配错误：%v", rep.Errors)
	}
}

// TestReconcileCatchesMissingGroup 四组少一组不得报一致。
func TestReconcileCatchesMissingGroup(t *testing.T) {
	sc, led, res, _ := runReal(t)
	res.Groups = res.Groups[:3]
	rep := Reconcile(sc, led, res)
	if rep.Reconciled {
		t.Fatal("缺少一个周期组时核对必须失败")
	}
}

// TestReconcileCatchesUnclassifiedRemoval 无法归类的摘除事件必须失败。
func TestReconcileCatchesUnclassifiedRemoval(t *testing.T) {
	sc, led, res, _ := runReal(t)
	res.Groups[0].Events = append(res.Groups[0].Events, AuditEvent{
		AtMS: 333000, GroupID: res.Groups[0].GroupID, Slot: "i-00",
		Kind: "probe_removal", Incident: "unknown-incident",
	})
	rep := Reconcile(sc, led, res)
	if rep.Reconciled {
		t.Fatal("存在未归类摘除时核对必须失败")
	}
}

// TestLoadInputsRejectsBadPeriod 周期不大于超时应在加载期报错。
func TestLoadInputsRejectsBadPeriod(t *testing.T) {
	dir := t.TempDir()
	scJSON := `{
      "scenario_id":"x",
      "clock":{"horizon_ms":1000,"time_unit":"ms"},
      "fleet":{"instances":4,"slot_id_pattern":"i-%02d","failure_threshold":2,"success_threshold":1,"hard_cap_ratio":0.5},
      "probe":{"timeout_ms":2000,"periods_ms":[1000,5000,10000,30000],"group_ids":["P1","P5","P10","P30"]},
      "dependency_events":[{"id":"e1","kind":"jitter","start_ms":100,"end_ms":200}]
    }`
	writeTestFile(t, dir+"/scenario.json", scJSON)
	ledJSON := `{"release_id":"R","total_batches":1,"batches":[],"drain_events":[
      {"slot":"i-00","batch":0,"drained_at_ms":1},{"slot":"i-01","batch":0,"drained_at_ms":1},
      {"slot":"i-02","batch":0,"drained_at_ms":1},{"slot":"i-03","batch":0,"drained_at_ms":1}],
      "add_events":[
      {"slot":"i-00","batch":0,"born_at_ms":1,"warm_until_ms":2},
      {"slot":"i-01","batch":0,"born_at_ms":1,"warm_until_ms":2},
      {"slot":"i-02","batch":0,"born_at_ms":1,"warm_until_ms":2},
      {"slot":"i-03","batch":0,"born_at_ms":1,"warm_until_ms":2}]}`
	writeTestFile(t, dir+"/release-records.json", ledJSON)
	if _, _, err := LoadInputs(dir); err == nil {
		t.Fatal("P=1000ms <= T=2000ms 应被拒绝")
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func approx2(a, b float64) bool { return absF(a-b) < 0.005 }
func approx6(a, b float64) bool { return absF(a-b) < 1e-6 }
func absF(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}
