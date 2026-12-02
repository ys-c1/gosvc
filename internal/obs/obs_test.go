package obs

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestSameSourceBaselineIsOrdered(t *testing.T) {
	b, _, _ := AnalyzeAll()
	if b.Adjacent != 0 || b.Inversions != 0 || b.MaxAbsError != 0 {
		t.Fatalf("同源基线应完全有序：%+v", b)
	}
	if b.PairTotal != 28 || b.AdjTotal != 7 {
		t.Fatalf("日志点应为 8 个（28 对、7 个相邻对），实为 %d/%d", b.PairTotal, b.AdjTotal)
	}
}

// 前提：跨机比较时间戳要求同一时钟源。不同源时排序必须失效，
// 且错序只可能来自漂移——同源基线已经证明顺序本身是稳的。
func TestDriftBreaksOrdering(t *testing.T) {
	_, groups, _ := AnalyzeAll()
	if len(groups) != 4 {
		t.Fatalf("应有四组漂移量，实为 %d", len(groups))
	}
	for _, g := range groups {
		if g.Inversions == 0 {
			t.Errorf("%s 应出现逆序，实为 0", g.Name)
		}
		if g.MaxAbsError == 0 {
			t.Errorf("%s 最大误差应非零", g.Name)
		}
		if len(g.Bad) == 0 {
			t.Errorf("%s 应至少有一处相邻错序明细", g.Name)
		}
		for _, b := range g.Bad {
			// 每一处错序都要能落到具体字段与漂移上。
			if b.Prev.Label == "" || b.Next.Label == "" {
				t.Errorf("%s 错序明细缺字段名：%+v", g.Name, b)
			}
			if b.PrevDrift == 0 && b.NextDrift == 0 {
				t.Errorf("%s 错序 %s->%s 两侧漂移均为 0，错序无从解释",
					g.Name, b.Prev.Label, b.Next.Label)
			}
			// 观测间隔与真实间隔的偏差，至少等于两侧漂移之差。
			wantErr := abs(b.PrevDrift - b.NextDrift)
			if abs(b.ObservedGap-b.TrueGap) != wantErr {
				t.Errorf("%s %s->%s 间隔偏差 %v 应等于漂移差 %v",
					g.Name, b.Prev.Label, b.Next.Label, abs(b.ObservedGap-b.TrueGap), wantErr)
			}
		}
	}
}

// 两秒与五分钟的对照：5 分钟漂移的误差/跨度应远大于 2 秒漂移，
// 且 SortedLabels 顺序应尽量与真实顺序不同。
func TestTwoSecondsVersusFiveMinutes(t *testing.T) {
	_, groups, _ := AnalyzeAll()
	g2s, g5m := groups[0], groups[2]
	if g5m.MaxAbsError <= g2s.MaxAbsError {
		t.Fatalf("5 分钟漂移最大误差应大于 2 秒：%v vs %v", g5m.MaxAbsError, g2s.MaxAbsError)
	}
	if g5m.ErrorShare <= g2s.ErrorShare {
		t.Fatalf("5 分钟漂移的误差/跨度应更大：%.1f vs %.1f", g5m.ErrorShare, g2s.ErrorShare)
	}
	if got := SortedLabels(g5m.Pairs); got[len(got)-1] != "app.end_at" {
		t.Fatalf("5 分钟漂移下应用结束应被推到末尾：%v", got)
	}
}

// 统一时钟源有效：用可信偏移回算后，四组都恢复完全有序。
func TestUnifiedSourceRestoresOrder(t *testing.T) {
	_, _, corrected := AnalyzeAll()
	for _, c := range corrected {
		if c.Adjacent != 0 || c.Inversions != 0 || c.MaxAbsError != 0 {
			t.Errorf("%s 回算后应完全对齐：相邻错序 %d，逆序对 %d，残余 %v",
				c.Name, c.Adjacent, c.Inversions, c.MaxAbsError)
		}
	}
}

// 统一时钟源的代价：外部源可用时对齐；整体不可用时错序有限；
// 只对部分机器可用时，错序显著更多——外部不可用反而更糟。
func TestUnifiedSourceDependencyDegrades(t *testing.T) {
	healthy, freeRun, partial := SourceTimeline()
	if healthy.Adjacent != 0 || healthy.Inversions != 0 {
		t.Fatalf("外部源可用时应完全对齐：%+v", healthy)
	}
	if len(freeRun) != len(partial) || len(freeRun) == 0 {
		t.Fatalf("自由运行与部分可用应成对出现：%d/%d", len(freeRun), len(partial))
	}
	free72, part72 := freeRun[len(freeRun)-1], partial[len(partial)-1]
	if part72.Result.Inversions <= free72.Result.Inversions {
		t.Fatalf("外部源部分不可用的错序应多于整队自由运行：%d vs %d",
			part72.Result.Inversions, free72.Result.Inversions)
	}
	// 残差应随未同步时长单调增长。
	for i := 1; i < len(freeRun); i++ {
		if freeRun[i].MaxResidual <= freeRun[i-1].MaxResidual {
			t.Fatalf("机器间偏差应随时长增长：%v -> %v",
				freeRun[i-1].MaxResidual, freeRun[i].MaxResidual)
		}
	}
}

// 集合 S 等于跨机可见的时间字段数：每个跨机字段都标记为统一墙钟，
// 每个本机字段都不进 S，且两个集合无交集、并集为全体字段。
func TestCrossMachineSetEqualsFieldCount(t *testing.T) {
	cross := CrossMachineFields()
	local := LocalFields()
	if len(cross)+len(local) != len(Points) {
		t.Fatalf("两个集合应恰好覆盖全部字段：%d+%d != %d", len(cross), len(local), len(Points))
	}
	if len(cross) != 8 {
		t.Fatalf("跨机可见时间字段应为 8 个，实为 %d", len(cross))
	}
	seen := map[string]bool{}
	for _, p := range cross {
		if seen[p.Field] {
			t.Errorf("字段重复：%s", p.Field)
		}
		seen[p.Field] = true
		if p.Clock != ClockUnifiedWall {
			t.Errorf("%s 是跨机字段，应取统一墙钟，实为 %v", p.Field, p.Clock)
		}
		if p.CompareWith == "" {
			t.Errorf("%s 是跨机字段，缺少比较对象", p.Field)
		}
	}
	for _, p := range local {
		if seen[p.Field] {
			t.Errorf("%s 同时出现在两个集合", p.Field)
		}
		if p.Clock != ClockMonotonic {
			t.Errorf("%s 只在本机使用，应取单调时钟，实为 %v", p.Field, p.Clock)
		}
	}
}

// 本机耗时应取单调时钟：单台机器内部墙钟相减只能抵消固定偏移，
// 处理期间发生的一次校时跳变仍会整段落进墙钟差值；单调时钟不受影响。
func TestLocalDurationsUseMonotonicClock(t *testing.T) {
	drifts := []Drift{{"app-1", 2 * time.Second}, {"app-2", -5 * time.Minute}}
	wall, mono := LocalDurations(drifts)
	if wall["app-1"] != mono["app-1"] || wall["app-2"] != mono["app-2"] {
		t.Fatalf("固定偏移在同机相减中本应抵消，实为 wall=%v mono=%v", wall, mono)
	}
	if mono["app-1"] != 640*time.Millisecond || mono["app-2"] != 900*time.Millisecond {
		t.Fatalf("单调时钟时长应等于真实处理时长：%v", mono)
	}

	// 处理期间机器被校时：墙钟差值多出整段跳变，单调时钟不受影响。
	jump := 90 * time.Second
	start, end := base.Add(300*time.Millisecond), base.Add(940*time.Millisecond)
	if got := end.Add(jump).Sub(start); got != mono["app-1"]+jump {
		t.Fatalf("墙钟在跳变后会污染时长：%v", got)
	}
}

// 事故复现：同一请求的应用 58s 与网关 6m03s 只差应用侧漂移。
func TestIncidentReplication(t *testing.T) {
	in := ReplicateIncident()
	if in.AppLocal != 58*time.Second {
		t.Fatalf("应用同机相减应为 58s，实为 %v", in.AppLocal)
	}
	if in.GatewayLocal != in.TrueElapsed {
		t.Fatalf("网关侧同机相减应等于真实端到端：%v vs %v", in.GatewayLocal, in.TrueElapsed)
	}
	// 网关同机相减、应用同机相减都是 58s 左右；只有跨机相减多出漂移。
	if in.TrueElapsed < 58*time.Second || in.TrueElapsed > 59*time.Second {
		t.Fatalf("网关真实端到端应约 58s：%v", in.TrueElapsed)
	}
	// 跨机相减 = 应用结束真实时刻 - 网关接收真实时刻 + 应用漂移。
	wantCross := in.Pairs[6].TrueAt.Sub(in.Pairs[0].TrueAt) + in.AppDrift
	if in.CrossDerived != wantCross {
		t.Fatalf("跨机相减应恰为应用结束到网关接收的真实间隔加漂移：%v vs %v",
			in.CrossDerived, wantCross)
	}
	if d := in.CrossDerived - (6*time.Minute + 3*time.Second); d > time.Second || d < -time.Second {
		t.Fatalf("跨机口径应约为 6m03s，实为 %v", in.CrossDerived)
	}
	trueOrder := strings.Join(SortedTrueLabels(in.Pairs), ",")
	stamped := strings.Join(SortedLabels(in.Pairs), ",")
	if trueOrder == stamped {
		t.Fatalf("漂移后落地顺序应不同于真实顺序：%s", stamped)
	}
	if !strings.HasPrefix(stamped, "gw.recv_at,gw.forward_at,db.begin_at,db.commit_at,gw.respond_at,") {
		t.Fatalf("网关与数据库应先于应用整段落地：%s", stamped)
	}
}

func TestReportRendersAllSections(t *testing.T) {
	var buf bytes.Buffer
	WriteIncidentReport(&buf, ReplicateIncident())
	b, groups, corrected := AnalyzeAll()
	WriteReport(&buf, b, groups, corrected)
	h, f, p := SourceTimeline()
	WriteSourceReport(&buf, h, f, p)

	out := buf.String()
	for _, want := range []string{
		"事故复现", "前提：跨机比较时间戳要求同一时钟源", "不同源：漂移导致排序失效",
		"统一时钟源：用已知偏移回算后可对齐", "错序明细：漂移、字段与占比偏差",
		"统一时钟源：可用时对齐", "G1 两台轻微漂移", "G4 极端漂移",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("报告缺少段落：%q", want)
		}
	}
}
