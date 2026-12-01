package poolq

import (
	"math"
	"testing"
	"time"
)

func oneSegment(t *testing.T, s Start) *RuleSet {
	t.Helper()
	rs, err := NewRuleSet([]Segment{{0, -1}}, []Start{s})
	if err != nil {
		t.Fatalf("NewRuleSet: %v", err)
	}
	return rs
}

func baseConfig(t *testing.T, s Start, dur time.Duration) Config {
	t.Helper()
	return Config{
		Workers:  8,
		Timeout:  300 * time.Millisecond,
		Rate:     0.98 * 8 / 0.1, // ρ=0.98,平均服务 100ms
		Service:  100 * time.Millisecond,
		Duration: dur,
		Seed:     7,
		Rules:    oneSegment(t, s),
	}
}

// 入队起算:所有排队超时请求的等待必须恰好等于 T(分布在 T 处截断),
// 所有已受理请求的排队等待必须严格小于 T。
func TestEnqueueStartTruncates(t *testing.T) {
	st, err := Simulate(baseConfig(t, StartEnqueue, 120*time.Second))
	if err != nil {
		t.Fatalf("Simulate: %v", err)
	}
	if st.QueueTimeouts == 0 {
		t.Fatal("饱和负载下应有排队超时")
	}
	if st.ExecTimeouts != 0 {
		t.Fatalf("入队起算下受理后不再计时,不应有执行被杀,实际 %d", st.ExecTimeouts)
	}
	if st.RejectWaitMin != st.RejectWaitMax || st.RejectWaitMin != 300*time.Millisecond {
		t.Fatalf("排队超时的等待应恒等于 T=300ms,实际 [%v, %v]",
			st.RejectWaitMin, st.RejectWaitMax)
	}
	if st.WaitMax >= 300*time.Millisecond {
		t.Fatalf("已受理请求的等待应严格小于 T,实际 max=%v", st.WaitMax)
	}
	if st.Admitted+st.TimedOut() != st.Total {
		t.Fatalf("计数不平: %d+%d != %d", st.Admitted, st.TimedOut(), st.Total)
	}
}

// 出队起算:排队等待无上限,最长等待应数倍于 T(长尾);执行超时
// 请求的排队等待分散,不再集中于单点。
func TestDequeueStartLongTail(t *testing.T) {
	st, err := Simulate(baseConfig(t, StartDequeue, 300*time.Second))
	if err != nil {
		t.Fatalf("Simulate: %v", err)
	}
	if st.WaitMax <= 3*300*time.Millisecond {
		t.Fatalf("出队起算应出现数倍于 T 的长尾等待,实际 max=%v", st.WaitMax)
	}
	if st.QueueTimeouts != 0 {
		t.Fatalf("出队起算下排队不计时,不应有排队超时,实际 %d", st.QueueTimeouts)
	}
	if st.ExecTimeouts == 0 {
		t.Fatal("执行超过 T 的请求应判执行超时")
	}
	if st.KillWaitMax <= st.KillWaitMin {
		t.Fatalf("执行超时请求的排队等待应分散,实际 [%v, %v]", st.KillWaitMin, st.KillWaitMax)
	}
	if st.Admitted+st.TimedOut() != st.Total {
		t.Fatalf("计数不平: %d+%d != %d", st.Admitted, st.TimedOut(), st.Total)
	}
}

// 规则条数必须等于段数,且段划分不重不漏。
func TestRuleSetCountEqualsSegments(t *testing.T) {
	if _, err := NewRuleSet([]Segment{{0, 4}, {4, -1}}, []Start{StartEnqueue}); err == nil {
		t.Fatal("2 段只给 1 条规则应报错")
	}
	if _, err := NewRuleSet([]Segment{{0, -1}}, []Start{StartEnqueue, StartDequeue}); err == nil {
		t.Fatal("1 段给 2 条规则应报错")
	}
	rs, err := NewRuleSet([]Segment{{0, 4}, {4, -1}}, []Start{StartDequeue, StartEnqueue})
	if err != nil {
		t.Fatalf("合法规则集应通过: %v", err)
	}
	if rs.Segments() != 2 {
		t.Fatalf("段数应为 2,实际 %d", rs.Segments())
	}
}

func TestRuleSetCoverage(t *testing.T) {
	cases := []struct {
		name  string
		segs  []Segment
		start []Start
	}{
		{"不从队首开始", []Segment{{1, -1}}, []Start{StartEnqueue}},
		{"段间空洞", []Segment{{0, 4}, {5, -1}}, []Start{StartEnqueue, StartEnqueue}},
		{"段间重叠", []Segment{{0, 5}, {4, -1}}, []Start{StartEnqueue, StartEnqueue}},
		{"末段未延伸到队尾", []Segment{{0, 4}, {4, 9}}, []Start{StartEnqueue, StartEnqueue}},
		{"空段", []Segment{{0, 0}, {0, -1}}, []Start{StartEnqueue, StartEnqueue}},
	}
	for _, tc := range cases {
		if _, err := NewRuleSet(tc.segs, tc.start); err == nil {
			t.Fatalf("%s: 应报错", tc.name)
		}
	}
}

// 分段规则按入队时位置生效:尾部段入队起算的请求仍在 T 处被拒(截断),
// 头部段出队起算的请求排队不计时、执行超时才被杀。
func TestSegmentedRuleSet(t *testing.T) {
	rs, err := NewRuleSet([]Segment{{0, 4}, {4, -1}}, []Start{StartDequeue, StartEnqueue})
	if err != nil {
		t.Fatalf("NewRuleSet: %v", err)
	}
	cfg := baseConfig(t, StartEnqueue, 120*time.Second)
	cfg.Rules = rs
	st, err := Simulate(cfg)
	if err != nil {
		t.Fatalf("Simulate: %v", err)
	}
	if st.QueueTimeouts == 0 {
		t.Fatal("尾部段入队起算应产生排队超时")
	}
	if st.RejectWaitMin != st.RejectWaitMax || st.RejectWaitMin != 300*time.Millisecond {
		t.Fatalf("入队起算段的排队超时等待应恒等于 T,实际 [%v, %v]",
			st.RejectWaitMin, st.RejectWaitMax)
	}
	if st.ExecTimeouts == 0 {
		t.Fatal("头部段出队起算应产生执行被杀")
	}
}

func TestErlangA(t *testing.T) {
	// 放弃概率在 [0,1),且随放弃速率 θ 单调上升。
	prev := 0.0
	for _, theta := range []float64{0.1, 0.5, 1, 3.33, 10, 100} {
		p := ErlangA(8, 76, 10, theta)
		if p < 0 || p >= 1 {
			t.Fatalf("Erlang A 应在 [0,1): θ=%v 时 %v", theta, p)
		}
		if p < prev-1e-12 {
			t.Fatalf("放弃概率应随 θ 单调不減: θ=%v 时 %v < %v", theta, p, prev)
		}
		prev = p
	}
	// θ→0 时放弃概率→0;θ→∞ 时系统退化为 M/M/c/c 损失系统,放弃概率→Erlang B。
	if p := ErlangA(8, 76, 10, 1e-6); p > 1e-3 {
		t.Fatalf("θ→0 放弃概率应→0,实际 %v", p)
	}
	// Erlang B(8, 7.6) 递归。
	eb := 1.0
	for n := 1; n <= 8; n++ {
		eb = 7.6 * eb / (float64(n) + 7.6*eb)
	}
	if p := ErlangA(8, 76, 10, 1e6); math.Abs(p-eb) > 1e-3 {
		t.Fatalf("θ→∞ 放弃概率应→Erlang B=%.4f,实际 %.4f", eb, p)
	}
}

func TestErlangC(t *testing.T) {
	// c=8, μ=10/s, λ=78.4/s:P(等待>0) 即 Erlang C,应在 (0,1)。
	p0 := ErlangC(8, 78.4, 10, 0)
	if p0 <= 0 || p0 >= 1 {
		t.Fatalf("Erlang C 应在 (0,1),实际 %v", p0)
	}
	// 等待超时的概率随 t 单调下降。
	prev := p0
	for _, ms := range []int{100, 300, 1000, 2000} {
		p := ErlangC(8, 78.4, 10, time.Duration(ms)*time.Millisecond)
		if p > prev+1e-12 {
			t.Fatalf("P(等待>t) 应单调不增: t=%dms 时 %v > %v", ms, p, prev)
		}
		prev = p
	}
	// 数值锚点:P(等待>300ms) = C·e^{-(80-78.4)·0.3}。
	want := p0 * math.Exp(-1.6*0.3)
	if got := ErlangC(8, 78.4, 10, 300*time.Millisecond); math.Abs(got-want) > 1e-12 {
		t.Fatalf("指数衰减项不符: got %v want %v", got, want)
	}
}

// 到达率不低于容量时拒绝仿真(队列无稳态,占比随仿真时长发散)。
func TestUnstableLoadRejected(t *testing.T) {
	cfg := baseConfig(t, StartEnqueue, 120*time.Second)
	cfg.Rate = 8 / 0.1 // ρ=1
	if _, err := Simulate(cfg); err == nil {
		t.Fatal("ρ>=1 应报错")
	}
}
