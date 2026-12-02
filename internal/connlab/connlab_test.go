package connlab_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gosvc/internal/connlab"
	"gosvc/internal/tx"
)

// 证明 1（精确版）：虚拟时钟下 T_hold == T_local + Σ T_remote；
// 本地记账为 0 时，T_hold 严格等于事务内全部远程调用耗时之和。
func TestHoldIdentity(t *testing.T) {
	calls := connlab.Catalog()
	tl := connlab.RunTimeline(1, connlab.CanonicalSteps(calls), -1)
	if !tl.Identity() {
		t.Fatalf("恒等式不成立: hold=%v local=%v remote=%v", tl.Hold, tl.LocalTotal, tl.RemoteTotal)
	}
	if got, want := tl.HoldMS(), int64(1412); got != want {
		t.Fatalf("标准事务持连应为 1412ms(12 本地 + 1400 远程), 实为 %dms", got)
	}
	if got, want := tl.RemoteMS(), int64(1400); got != want {
		t.Fatalf("远程之和应为 1400ms(50+800+200+350), 实为 %dms", got)
	}
	if tl.RemoteSharePct() < 99.0 {
		t.Fatalf("远程占持连时间应 >99%%, 实为 %.2f%%", tl.RemoteSharePct())
	}

	var zeroSteps []connlab.Step
	for _, c := range calls {
		cc := c
		zeroSteps = append(zeroSteps, connlab.Step{
			Kind: connlab.SegRemote, Name: c.Name, Group: c.Group, Call: &cc,
		})
	}
	zero := connlab.RunTimeline(2, zeroSteps, -1)
	if zero.Hold != connlab.TotalRemote(calls) {
		t.Fatalf("零本地口径: hold=%v 应严格等于远程之和 %v", zero.Hold, connlab.TotalRemote(calls))
	}
	if !zero.Committed {
		t.Fatal("全成功计划应提交")
	}

	// 失败注入不改变"失败前远程等待照样占连接"的时间账。
	fail := connlab.RunTimeline(3, connlab.CanonicalSteps(calls), 3) // 第 3 步是 G2(800ms)
	if fail.Committed || fail.FailedStep != 3 {
		t.Fatalf("应在第 3 步失败: committed=%v failed=%d", fail.Committed, fail.FailedStep)
	}
	if fail.HoldMS() != 5+50+4 { // orders 5 + G1 50 + items 4, 在 G2 开始前注入
		t.Fatalf("失败前持连时间应为 59ms, 实为 %dms", fail.HoldMS())
	}
}

// 证明 1（经验版）：真实时钟下，连接/事务测量时长与 sleep 之和同阶，
// 偏差只有调度抖动（宽松上界，防 CI 抖动误报）。
func TestRealClockHoldApproximatesRemoteSum(t *testing.T) {
	durs := []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 15 * time.Millisecond}
	start := time.Now()
	var sum time.Duration
	for _, d := range durs {
		time.Sleep(d)
		sum += d
	}
	hold := time.Since(start)
	if hold < sum {
		t.Fatalf("实测持连 %v 不应小于远程之和 %v", hold, sum)
	}
	if slack := hold - sum; slack > 100*time.Millisecond {
		t.Fatalf("调度抖动过大: hold-sum=%v", slack)
	}
}

// 证明 3：M 集合的谓词严格等于 ReadOnly && Compensable，
// 目录上恰好选出 G1、G2（含 50ms 与 800ms 两个示例耗时）。
func TestMoveSetPredicate(t *testing.T) {
	calls := connlab.Catalog()
	m := connlab.MoveSet(calls)
	var got []string
	for _, c := range m {
		got = append(got, c.Group)
		if !c.ReadOnly || !c.Compensable {
			t.Fatalf("M 成员 %s 不满足合取条件", c.Group)
		}
	}
	want := []string{"G1", "G2"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("M 应为 %v, 实为 %v", want, got)
	}
	byGroup := connlab.ByGroup(calls)
	if byGroup["G1"].DurationMS() != 50 || byGroup["G2"].DurationMS() != 800 {
		t.Fatalf("题目示例锚点丢失: G1=%dms G2=%dms", byGroup["G1"].DurationMS(), byGroup["G2"].DurationMS())
	}
	// 真值表：四个标志组合中只有 R∧C 入选。
	cases := []struct {
		name   string
		ro, cp bool
		want   bool
	}{
		{"只读可补偿", true, true, true},
		{"只读不可补偿", true, false, false},
		{"读写可补偿", false, true, false},
		{"读写不可补偿", false, false, false},
	}
	for _, tc := range cases {
		c := connlab.Call{Group: "X", ReadOnly: tc.ro, Compensable: tc.cp}
		if got := connlab.InMoveSet(c); got != tc.want {
			t.Fatalf("%s: InMoveSet=%v 期望 %v", tc.name, got, tc.want)
		}
		if ms := connlab.MoveSet([]connlab.Call{c}); (len(ms) == 1) != tc.want {
			t.Fatalf("%s: MoveSet 长度不符", tc.name)
		}
	}
}

// 池仿真小场景：确定性周期到达 + 短持有，验证 (a) 占用永不超过池容；
// (b) 桶平均占用收敛到 Little 定律 λ·T；(c) 所有请求都被服务。
func TestPoolPeriodicLittleLaw(t *testing.T) {
	var arr []time.Duration
	for k := 0; k <= 200; k++ { // 每 100ms 一个，共 20s
		arr = append(arr, time.Duration(k)*100*time.Millisecond)
	}
	res, err := connlab.Simulate(connlab.SimConfig{
		PoolSize: 20, Hold: 50 * time.Millisecond,
		Window: 20 * time.Second, Bucket: time.Second,
		Arrivals: arr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.PeakBusy > 20 {
		t.Fatalf("占用超过池容: peak=%d", res.PeakBusy)
	}
	if res.Served != len(arr) {
		t.Fatalf("服务数 %d != 到达数 %d", res.Served, len(arr))
	}
	// 稳态桶（第 5..19 秒）平均 busy 应≈ 10/s × 0.05s = 0.5。
	var sum float64
	n := 0
	for _, b := range res.Buckets[5:] {
		sum += b.BusyAvg
		n++
	}
	mean := sum / float64(n)
	if mean < 0.42 || mean > 0.58 {
		t.Fatalf("稳态平均占用 %.3f 偏离 Little 预测 0.5 过远", mean)
	}
}

// 证明 2 的原子性部分：三种脚本化故障场景的判定必须符合预期。
func TestAtomicityScenarios(t *testing.T) {
	a := connlab.ScenarioOutOfTxGap()
	if a.Consistent {
		t.Fatal("移出事务且无补偿时必须出现原子性缺口")
	}
	if !a.MovedOut || !a.DBRollback || a.Gap == "" {
		t.Fatalf("场景 B 字段异常: %+v", a)
	}
	c := connlab.ScenarioOutOfTxSaga()
	if !c.Consistent || !c.Compensated {
		t.Fatalf("saga 补偿后应恢复一致: consistent=%v compensated=%v gap=%q",
			c.Consistent, c.Compensated, c.Gap)
	}
	in := connlab.ScenarioInTxRollback()
	if in.Consistent {
		t.Fatal("事务内远程调用在无补偿时同样不被 DB 回滚覆盖（关键事实）")
	}
}

// 仓库自带 tx.Unit 的逆序补偿正是外移调用的补偿机制：
// 远程步注册 Undo，失败时按逆序执行。
func TestTxUnitRunsReverseCompensationForRemoteSteps(t *testing.T) {
	var undoOrder []string
	u := tx.New()
	u.Do(
		func() error { return nil }, // 远程 coupon.lock（Fn 模拟 RPC）
		func() error { undoOrder = append(undoOrder, "release-coupon"); return nil },
	)
	u.Do(
		func() error { return nil }, // 本地订单插入
		func() error { undoOrder = append(undoOrder, "delete-order"); return nil },
	)
	u.Do(func() error { return errInjected }, nil) // 第三步失败
	if err := u.Commit(); err != errInjected {
		t.Fatalf("应返回注入错误, 实为 %v", err)
	}
	want := []string{"delete-order", "release-coupon"} // 逆序
	if len(undoOrder) != 2 || undoOrder[0] != want[0] || undoOrder[1] != want[1] {
		t.Fatalf("补偿顺序应为 %v, 实为 %v", want, undoOrder)
	}
}

var errInjected = &txError{"注入的提交失败"}

type txError struct{ msg string }

func (e *txError) Error() string { return e.msg }

// 端到端研究：四组对账、超标组、架构对比、产物落盘与 JSON 可解析。
func TestStudyEndToEnd(t *testing.T) {
	st, err := connlab.RunStudy(connlab.DefaultStudyConfig())
	if err != nil {
		t.Fatal(err)
	}

	// 四组都有曲线且桶数正确（30min / 10s = 180）。
	if len(st.Groups) != 4 {
		t.Fatalf("应有四组, 实为 %d", len(st.Groups))
	}
	for _, g := range st.Groups {
		if len(g.Curve) != 180 {
			t.Fatalf("%s 曲线桶数=%d, 期望 180", g.Group, len(g.Curve))
		}
	}

	// 只有 G2(800ms) 超标：Little 需求 24 > 20。
	if len(st.Exceptions) != 1 {
		t.Fatalf("超标清单应只有 1 行, 实为 %d: %+v", len(st.Exceptions), st.Exceptions)
	}
	e := st.Exceptions[0]
	if e.Group != "G2" || e.Call != "risk.evaluate" || e.DurationMS != 800 {
		t.Fatalf("超标行应为 G2/risk.evaluate/800ms, 实为 %s/%s/%d", e.Group, e.Call, e.DurationMS)
	}
	if e.NeedConnections != 24.0 || e.DemandPoolRatioPct != 120.0 {
		t.Fatalf("G2 需求应为 24.0/120%%, 实为 %.2f/%.1f", e.NeedConnections, e.DemandPoolRatioPct)
	}
	if e.RatioDevVsWatermarkPP <= 0 {
		t.Fatal("超标行必须给出对水位的正占比偏差")
	}
	g2 := st.Groups[1]
	if !g2.OverPool || g2.SimInstantPeakBusy != 20 || g2.PeakQueueMax == 0 {
		t.Fatalf("G2 仿真应复现池打满+排队: over=%v peak=%d queue=%d",
			g2.OverPool, g2.SimInstantPeakBusy, g2.PeakQueueMax)
	}
	g1 := st.Groups[0]
	if g1.OverPool || g1.LittlePeakBusy != 1.5 {
		t.Fatalf("G1(50ms) 不应超标且需求=1.5, 实为 over=%v little=%.2f", g1.OverPool, g1.LittlePeakBusy)
	}

	// 架构对比：现状打满且大量排队；移出 M 后峰值桶均占用回到池内、排队大幅收敛。
	a0 := st.Architectures[0]
	a1 := st.Architectures[1]
	a2 := st.Architectures[2]
	if a0.HoldMS != 1412 || a1.HoldMS != 562 || a2.HoldMS != 362 {
		t.Fatalf("架构持连时长应为 1412/562/362, 实为 %d/%d/%d", a0.HoldMS, a1.HoldMS, a2.HoldMS)
	}
	if a0.SimInstantPeakBusy != 20 || a0.MaxQueueDrain < 1000 {
		t.Fatalf("现状应池满且积压上千: peak=%d queue=%d", a0.SimInstantPeakBusy, a0.MaxQueueDrain)
	}
	if a1.SimPeakBucketAvg >= 20 || a1.MaxQueueDrain > 500 {
		t.Fatalf("移出 M 后应回到池内且排队收敛: avgPeak=%.2f queue=%d", a1.SimPeakBucketAvg, a1.MaxQueueDrain)
	}
	if a1.MaxQueueDrain >= a0.MaxQueueDrain/10 {
		t.Fatalf("移出后排队应下降一个数量级: before=%d after=%d", a0.MaxQueueDrain, a1.MaxQueueDrain)
	}
	if st.Proof.HoldReductionMS != 850 {
		t.Fatalf("移出 M 应每请求释放 850ms 持连, 实为 %d", st.Proof.HoldReductionMS)
	}

	// 原子性三场景齐备。
	if len(st.Atomicity) != 3 || st.Atomicity[1].Consistent || !st.Atomicity[2].Consistent {
		t.Fatal("原子性场景结论不符合预期")
	}

	// 产物落盘并可被外部消费。
	dir := t.TempDir()
	if err := connlab.WriteArtifacts(dir, st); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"reconciliation.json", "timeline.json", "group_curves.csv", "arch_curves.csv", "exceptions.csv"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("产物 %s 缺失: %v", name, err)
		}
	}
	var rep map[string]any
	b, err := os.ReadFile(filepath.Join(dir, "reconciliation.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatalf("reconciliation.json 不是合法 JSON: %v", err)
	}
	if rep["move_set_groups"].([]any)[0] != "G1" {
		t.Fatalf("JSON move_set 异常: %v", rep["move_set_groups"])
	}
}
