package rollout

import (
	"strings"
	"testing"

	"gosvc/internal/health"
)

func TestDecisionTableThreeDistinctStates(t *testing.T) {
	if err := VerifyDecisionTable(); err != nil {
		t.Fatal(err)
	}
	tbl := DecisionTable()
	if len(tbl) != 3 {
		t.Fatalf("判定表应为 3 段，实为 %d", len(tbl))
	}
	if tbl[0].State != health.StateUnknown {
		t.Fatalf("第一段必须是 Unknown（独立成段），实为 %s", tbl[0].State)
	}
	if len(MappingMatrix()) != 12 {
		t.Fatalf("映射矩阵应为 3 状态 × 4 策略 = 12 格")
	}
}

func TestAdmissionMappingSemantics(t *testing.T) {
	cases := []struct {
		policy Policy
		state  health.State
		want   bool
	}{
		{PolicyThreeState, health.StateUnknown, false},
		{PolicyThreeState, health.StateReady, true},
		{PolicyThreeState, health.StateUnhealthy, false},
		{PolicyUnknownAsReady, health.StateUnknown, true}, // 错误映射 A
		{PolicyUnknownAsReady, health.StateReady, true},
		{PolicyUnknownAsReady, health.StateUnhealthy, false},
		{PolicyUnknownAsUnhealthy, health.StateUnknown, false}, // 流量面不放流
		{PolicyUnknownAsUnhealthy, health.StateReady, true},
		{PolicyLegacyAlwaysOK, health.StateUnknown, true},
		{PolicyLegacyAlwaysOK, health.StateUnhealthy, true}, // 旧 /health 恒 ok：故障期仍放流
	}
	for _, c := range cases {
		if got := Admission(c.policy, c.state); got != c.want {
			t.Fatalf("Admission(%s,%s)=%v want %v", c.policy, c.state, got, c.want)
		}
	}
}

func TestFourGroupHeadlineRates(t *testing.T) {
	b := RunBench()
	wantRate := map[string]float64{"G1": 0.70, "G2": 2.75, "G3": 8.50, "G4": 21.00}
	wantStartup := map[string]int{"G1": 14, "G2": 55, "G3": 170, "G4": 420}
	if len(b.Groups) != 4 {
		t.Fatalf("应有四组，实为 %d", len(b.Groups))
	}
	for _, gb := range b.Groups {
		g := gb.Group
		if g.StartupMS != wantStartup[g.ID] {
			t.Fatalf("%s 耗时=%d， want %d", g.ID, g.StartupMS, wantStartup[g.ID])
		}
		h := gb.Headline
		if h.ErrorRatePct != wantRate[g.ID] {
			t.Fatalf("%s 头条错误率=%.2f%%， want %.2f%%（failed=%d admitted=%d）",
				g.ID, h.ErrorRatePct, wantRate[g.ID], h.FailedRequests, h.AdmittedRequests)
		}
		if h.AdmittedRequests != DefaultReplayN {
			t.Fatalf("%s 重放请求数应为 %d", g.ID, DefaultReplayN)
		}
	}
}

func TestCorrectThreeStateNeverSendsBadTraffic(t *testing.T) {
	b := RunBench()
	for _, gb := range b.Groups {
		for name, tr := range map[string]TrafficResult{
			"correct50":             gb.Correct50,
			"correct200":            gb.Correct200,
			"pessimisticTraffic200": gb.PessimisticTraffic200,
		} {
			if tr.FailedRequests != 0 || tr.ErrorRatePct != 0 {
				t.Fatalf("%s/%s 正确三段判定不应有失败请求：failed=%d rate=%.2f",
					gb.Group.ID, name, tr.FailedRequests, tr.ErrorRatePct)
			}
			if tr.AdmittedRequests == 0 {
				t.Fatalf("%s/%s Ready 后应放流，admitted=0", gb.Group.ID, name)
			}
		}
	}
}

func TestUnknownAsReadyProducesWrongTraffic(t *testing.T) {
	b := RunBench()
	for _, gb := range b.Groups {
		o := gb.Optimistic200
		if o.FailedRequests == 0 {
			t.Fatalf("%s 把 Unknown 当 Ready 必须产生失败请求", gb.Group.ID)
		}
		if o.WrongWindowRequests == 0 {
			t.Fatalf("%s Unknown 窗口必须有被误放的请求", gb.Group.ID)
		}
		if o.FailureByDependency["db"] == 0 {
			t.Fatalf("%s 最早的失败应可归因到 db 等未连依赖，归因=%v", gb.Group.ID, o.FailureByDependency)
		}
		// 错误率随启动耗时单调上升。
	}
	rates := []float64{
		b.Groups[0].Optimistic200.ErrorRatePct,
		b.Groups[1].Optimistic200.ErrorRatePct,
		b.Groups[2].Optimistic200.ErrorRatePct,
		b.Groups[3].Optimistic200.ErrorRatePct,
	}
	for i := 1; i < 4; i++ {
		if rates[i] <= rates[i-1] {
			t.Fatalf("乐观映射错误率应随启动耗时递增：%v", rates)
		}
	}
}

func TestTimeoutContrastTimelines(t *testing.T) {
	b := RunBench()
	for _, gb := range b.Groups {
		t50 := gb.Timeline50
		t200 := gb.Timeline200
		if len(t50) == 0 || len(t200) == 0 {
			t.Fatalf("%s 时间线为空", gb.Group.ID)
		}
		// 200ms 下 G1/G2/G3 首轮即全过（最慢依赖分别 14/55/170 < 200）。
		switch gb.Group.ID {
		case "G1", "G2", "G3":
			if t200[0].State != health.StateReady {
				t.Fatalf("%s 200ms 首轮应 Ready，实为 %s %+v", gb.Group.ID, t200[0].State, t200[0].Outcomes)
			}
		case "G4":
			if t200[0].State != health.StateUnhealthy {
				t.Fatalf("G4 最慢 420ms > 200，首轮应 Unhealthy")
			}
		}
		// 50ms 下 G2/G3/G4 首轮必有 timeout（G2 最慢 55>50）。
		switch gb.Group.ID {
		case "G2", "G3", "G4":
			hasTimeout := false
			for _, o := range t50[0].Outcomes {
				if o.Status == "timeout" {
					hasTimeout = true
				}
			}
			if !hasTimeout {
				t.Fatalf("%s 50ms 首轮应出现 timeout：%+v", gb.Group.ID, t50[0].Outcomes)
			}
		}
		// 两条时间线最终都收敛到 Ready。
		if t50[len(t50)-1].State != health.StateReady || t200[len(t200)-1].State != health.StateReady {
			t.Fatalf("%s 时间线最终应 Ready", gb.Group.ID)
		}
	}
}

func TestPessimisticFailFastGateNeverStarts(t *testing.T) {
	b := RunBench()
	for _, gb := range b.Groups {
		g := gb.GateFailFast
		if g.RolloutCompleted || g.EverReachedReady {
			t.Fatalf("%s fail-fast 闸门下滚动不应完成/到达 Ready", gb.Group.ID)
		}
		if g.KilledDuringUnknown != DefaultGateAttempts || len(g.Attempts) != DefaultGateAttempts {
			t.Fatalf("%s 应有 %d 次尝试且全部死于 Unknown，got killed=%d attempts=%d",
				gb.Group.ID, DefaultGateAttempts, g.KilledDuringUnknown, len(g.Attempts))
		}
		for _, a := range g.Attempts {
			if a.ObservedState != health.StateUnknown || a.MappedState != health.StateUnhealthy {
				t.Fatalf("%s 尝试 %d 观测/映射错误：%s -> %s", gb.Group.ID, a.Attempt, a.ObservedState, a.MappedState)
			}
			if a.RoundCompletedBeforeKill {
				t.Fatalf("%s 尝试 %d 被杀时首轮不应已完成", gb.Group.ID, a.Attempt)
			}
		}
		// 对照：不 fail-fast 的纯探针语义最终能起来，只是有延迟。
		po := gb.GatePollOnly
		if !po.RolloutCompleted || !po.EverReachedReady || po.StallUntilReadyMS <= 0 {
			t.Fatalf("%s poll-only 对照应最终完成并记录延迟", gb.Group.ID)
		}
	}
}

func TestReconcileFlagsAndDeviations(t *testing.T) {
	b := RunBench()
	records := BuildReleaseRecords(b)
	rep := Reconcile(b.Groups, records, DefaultThresholdPct)

	if len(rep.Rows) != 4 {
		t.Fatalf("应有 4 行核对结果，实为 %d", len(rep.Rows))
	}
	var flagged []string
	for _, r := range rep.Flagged {
		flagged = append(flagged, r.GroupID)
		if r.StartupMS <= 0 || r.Verdict == "" {
			t.Fatalf("%s 超标行必须写出耗时与判定", r.GroupID)
		}
		if r.OverThresholdPP <= 0 {
			t.Fatalf("%s 超标行超线偏差应为正", r.GroupID)
		}
	}
	if strings.Join(flagged, ",") != "G2,G3,G4" {
		t.Fatalf("超标组应为 G2,G3,G4，实为 %v", flagged)
	}
	if !rep.Reconciled || rep.MaxAbsDeltaPP > 0.1 {
		t.Fatalf("两套口径应核对一致（≤0.1pp），maxDelta=%.2f", rep.MaxAbsDeltaPP)
	}
	// G2 的网格粒度偏差应为 -0.01pp（重放 2.75 vs 台账 2.76）。
	var g2 *ReconcileRow
	for i := range rep.Rows {
		if rep.Rows[i].GroupID == "G2" {
			g2 = &rep.Rows[i]
		}
	}
	if g2 == nil || g2.DeltaPP != -0.01 {
		t.Fatalf("G2 核对偏差应为 -0.01pp，实为 %+v", g2)
	}
	md := RenderMarkdown(rep)
	for _, want := range []string{"四组启动耗时", "G2", "G3", "G4", "耗时", "判定", "占比偏差", "2.75%", "21.00%"} {
		if !strings.Contains(md, want) {
			t.Fatalf("reconciliation.md 应包含 %q", want)
		}
	}
}

func TestStateAtInitialUnknown(t *testing.T) {
	g := DefaultGroups()[2] // G3
	ev := BuildTimeline(g, 200, DefaultIntervalMS)
	if got := StateAt(ev, 0); got != health.StateUnknown {
		t.Fatalf("t=0 应为 unknown，实为 %s", got)
	}
	if got := StateAt(ev, ev[0].EndMS); got != health.StateReady {
		t.Fatalf("首轮结束时刻应采用首轮结论 ready，实为 %s", got)
	}
}
