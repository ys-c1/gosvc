package startup

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var fourGroups = ExampleGroups()

func TestReport(t *testing.T) {
	rep := Run(fourGroups, Options{FireWindow: 60 * time.Second, Trials: 40000, Seed: 7, SpotFire: 6 * time.Second})
	t.Log("\n" + rep.String())

	// 每组实测失败率都应落在理论值附近；理论值本身必须等于延迟超过触发时刻的概率。
	for _, g := range rep.Groups {
		if math.Abs(g.RateDeviation) > 0.01 {
			t.Errorf("%s: 实测失败率 %.4f 与理论 %.4f 偏差过大", g.Group.Name, g.ObservedRate, g.PredictedRate)
		}
		if g.GatedFailures != 0 {
			t.Errorf("%s: 等待依赖就绪后仍失败 %d 次", g.Group.Name, g.GatedFailures)
		}
		// 慢于火线的依赖，其单条件占比偏差同样应靠近 0。
		for _, d := range g.Deps {
			if d.FalseAtFire == 0 {
				continue
			}
			if math.Abs(d.ShareDeviation) > 0.01 {
				t.Errorf("%s/%s: 占比偏差 %+.4f 过大", g.Group.Name, d.Name, d.ShareDeviation)
			}
		}
	}
}

// 无启动依赖时，首次执行失败当且仅当最慢依赖的就绪时刻晚于任务首次触发时刻。
func TestBootFailureIsExactlyDependencyLateness(t *testing.T) {
	deps := []Dep{{Name: "db", Duration: 5 * time.Second}, {Name: "cache", Duration: 30 * time.Second}}
	ready := 30 * time.Second

	cases := []struct {
		fire time.Duration
		want bool
	}{
		{0, true},
		{1 * time.Second, true},
		{29*time.Second + 999*time.Millisecond, true},
		{30 * time.Second, false}, // 恰好就绪即可用；边界测度为 0，不影响概率
		{30*time.Second + time.Nanosecond, false},
		{90 * time.Second, false},
	}
	for _, c := range cases {
		if got := Evaluate(deps, c.fire).Failed; got != c.want {
			t.Errorf("fire=%s: Failed=%v，期望 %v", c.fire, got, c.want)
		}
	}
	if got := Evaluate(deps, 10*time.Second).Failing; len(got) != 1 || got[0] != "cache" {
		t.Errorf("fire=10s 时未就绪条件应为 [cache]，实为 %v", got)
	}
	_ = ready
}

// 失败概率 P(max_i d_i > F)，F ~ U[0,W)，等于 min(1, max_i d_i / W)。
func TestFailureRateEqualsProbability(t *testing.T) {
	const w = 60 * time.Second
	cases := []struct {
		deps []Dep
		want float64
	}{
		{[]Dep{{Name: "a", Duration: 5 * time.Second}}, 5.0 / 60},
		{[]Dep{{Name: "a", Duration: 90 * time.Second}}, 1},
		{[]Dep{
			{Name: "a", Duration: 5 * time.Second},
			{Name: "b", Duration: 90 * time.Second},
		}, 1},
		{[]Dep{
			{Name: "a", Duration: 15 * time.Second},
			{Name: "b", Duration: 30 * time.Second},
		}, 0.5},
	}
	for _, c := range cases {
		rep := Run([]Group{{Name: "g", Deps: c.deps}}, Options{FireWindow: w, Trials: 50000, Seed: 11})
		g := rep.Groups[0]
		if math.Abs(g.PredictedRate-c.want) > 1e-9 {
			t.Errorf("%v: 理论失败率 %.6f，期望 %.6f", c.deps, g.PredictedRate, c.want)
		}
		if math.Abs(g.ObservedRate-c.want) > 0.01 {
			t.Errorf("%v: 实测失败率 %.6f，期望 %.6f", c.deps, g.ObservedRate, c.want)
		}
	}
}

// 等待条件就绪消除失败，但执行时刻被推到最慢依赖，启动时间上限由最慢依赖决定。
func TestGatingRemovesFailuresAtCostOfSlowestDependency(t *testing.T) {
	for _, g := range fourGroups {
		ready := g.ReadyAt()
		var maxRan, maxDelay time.Duration
		for _, fire := range []time.Duration{0, time.Second, 7 * time.Second, 59 * time.Second} {
			b := EvaluateGated(g.Deps, fire)
			if b.Failed {
				t.Errorf("%s fire=%s: 等待后不应失败", g.Name, fire)
			}
			if b.ReadyAt != ready {
				t.Errorf("%s: 就绪时刻应为最慢依赖 %s，实为 %s", g.Name, ready, b.ReadyAt)
			}
			wantRan := fire
			if ready > wantRan {
				wantRan = ready
			}
			if b.RanAt != wantRan {
				t.Errorf("%s fire=%s: 执行时刻应为 %s，实为 %s", g.Name, fire, wantRan, b.RanAt)
			}
			if b.AddedDelay != wantRan-fire {
				t.Errorf("%s fire=%s: 额外等待应为 %s，实为 %s", g.Name, fire, wantRan-fire, b.AddedDelay)
			}
			if b.RanAt > maxRan {
				maxRan = b.RanAt
			}
			if b.AddedDelay > maxDelay {
				maxDelay = b.AddedDelay
			}
		}
		// 最坏情况：任务在启动瞬间触发，启动时间被完整拉到最慢依赖。
		if maxDelay != ready {
			t.Errorf("%s: 最坏额外等待应为 %s，实为 %s", g.Name, ready, maxDelay)
		}
	}
}

func TestGateConditionCountEqualsStrongDeps(t *testing.T) {
	strong := []StrongDep{
		{Name: "db", Probe: func(context.Context) error { return nil }},
		{Name: "cache", Probe: func(context.Context) error { return nil }},
		{Name: "queue", Probe: func(context.Context) error { return nil }},
	}
	g, err := NewGate(strong)
	if err != nil {
		t.Fatal(err)
	}
	if g.Count() != len(strong) {
		t.Fatalf("条件数 %d 应等于强依赖数 %d", g.Count(), len(strong))
	}
	conds := g.Conditions()
	for i, c := range conds {
		if c.Dep != strong[i].Name {
			t.Errorf("条件 %d 对应 %q，期望 %q", i, c.Dep, strong[i].Name)
		}
	}
	// 条件集合是副本，外部改动不影响闸门。
	conds[0].Dep = "mutated"
	if g.Conditions()[0].Dep != "db" {
		t.Error("Conditions 应返回副本")
	}
}

func TestGateWaitsUntilAllConditionsReady(t *testing.T) {
	var n atomic.Int32
	ready := func(context.Context) error { return nil }
	late := func(context.Context) error {
		if n.Add(1) < 3 {
			return errors.New("not ready")
		}
		return nil
	}
	g, err := NewGate([]StrongDep{{Name: "db", Probe: ready}, {Name: "cache", Probe: late}})
	if err != nil {
		t.Fatal(err)
	}
	g.PollInterval = time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := g.Wait(ctx); err != nil {
		t.Fatalf("全部条件就绪后应放行: %v", err)
	}
	if got := n.Load(); got < 3 {
		t.Fatalf("应轮询到第 3 次才放行，实为 %d 次", got)
	}
}

func TestGateReportsPendingAndTimeout(t *testing.T) {
	g, err := NewGate([]StrongDep{
		{Name: "db", Probe: func(context.Context) error { return nil }},
		{Name: "cache", Probe: func(context.Context) error { return errors.New("refused") }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if pending := g.Pending(context.Background()); len(pending) != 1 || pending[0] != "cache" {
		t.Fatalf("未就绪条件应为 [cache]，实为 %v", pending)
	}
	g.PollInterval = time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err = g.Wait(ctx)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("应因超时失败，实为 %v", err)
	}
	if !strings.Contains(err.Error(), "cache") {
		t.Fatalf("超时错误应列出未就绪条件 cache：%v", err)
	}
}

func TestGateProbeTimeoutDoesNotBlock(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	g, err := NewGate([]StrongDep{
		{Name: "hang", Probe: func(context.Context) error { <-block; return nil }},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.ProbeTimeout = 20 * time.Millisecond
	start := time.Now()
	pending := g.Pending(context.Background())
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("探活超时未生效，耗时 %s", elapsed)
	}
	if len(pending) != 1 || pending[0] != "hang" {
		t.Fatalf("超时应记为未就绪，实为 %v", pending)
	}
}

func TestNewGateRejectsInvalidStrongDeps(t *testing.T) {
	cases := []struct {
		name string
		deps []StrongDep
	}{
		{"空集合", nil},
		{"空名", []StrongDep{{Name: " ", Probe: func(context.Context) error { return nil }}}},
		{"缺探活", []StrongDep{{Name: "db"}}},
		{"重复", []StrongDep{
			{Name: "db", Probe: func(context.Context) error { return nil }},
			{Name: "db", Probe: func(context.Context) error { return nil }},
		}},
	}
	for _, c := range cases {
		if _, err := NewGate(c.deps); err == nil {
			t.Errorf("%s: 应拒绝", c.name)
		}
	}
}

func TestSpotLogShowsDurationsConditionsAndFailure(t *testing.T) {
	g := Group{Name: "C", Deps: []Dep{
		{Name: "db", Duration: 5 * time.Second},
		{Name: "cache", Duration: 90 * time.Second},
	}}
	boot := Evaluate(g.Deps, 6*time.Second)
	if !boot.Failed || boot.FirstFailed != "cache" {
		t.Fatalf("6s 触发应因 cache 未就绪而失败，实为 %+v", boot)
	}
	log := formatBootLog(boot, EvaluateGated(g.Deps, 6*time.Second))
	for _, want := range []string{"cache.ready(还需84.000s)", "失败", "t=90.000s", "额外等待 84.000s"} {
		if !strings.Contains(log, want) {
			t.Errorf("日志缺少 %q：\n%s", want, log)
		}
	}
}

func TestRunIsDeterministic(t *testing.T) {
	opt := Options{FireWindow: time.Minute, Trials: 1000, Seed: 42}
	a := Run(fourGroups, opt)
	b := Run(fourGroups, opt)
	if a.String() != b.String() {
		t.Fatal("同 seed 同参数的报告应可复现")
	}
}

func ExampleGate() {
	checks := map[string]bool{"db": true, "cache": false}
	strong := []StrongDep{
		{Name: "db", Probe: func(context.Context) error {
			if checks["db"] {
				return nil
			}
			return errors.New("db down")
		}},
		{Name: "cache", Probe: func(context.Context) error {
			if checks["cache"] {
				return nil
			}
			return errors.New("cache down")
		}},
	}
	g, _ := NewGate(strong)
	fmt.Println(g.Count(), g.Pending(context.Background()))
	// Output: 2 [cache]
}
