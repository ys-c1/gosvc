package health

import "testing"

func TestTrackerInitialStateIsUnknown(t *testing.T) {
	tr := NewTracker()
	if got := tr.State(); got != StateUnknown {
		t.Fatalf("新 Tracker 初态必须是 unknown，实为 %q", got)
	}
	st, last := tr.Snapshot()
	if st != StateUnknown || last != nil {
		t.Fatalf("首轮完成前 Snapshot 应为 (unknown, nil)，实为 (%s, %+v)", st, last)
	}
	if tr.Round() != 0 {
		t.Fatalf("首轮完成前轮数应为 0，实为 %d", tr.Round())
	}
}

func TestStateFromDetailIsAllPassRule(t *testing.T) {
	cases := []struct {
		name   string
		detail map[string]string
		want   State
	}{
		{"三项全过", map[string]string{"db": "ok", "cache": "ok", "mq": "ok"}, StateReady},
		{"空依赖集", map[string]string{}, StateReady},
		{"一项错误", map[string]string{"db": "ok", "cache": "dial refused", "mq": "ok"}, StateUnhealthy},
		{"一项超时", map[string]string{"db": "timeout", "cache": "ok", "mq": "ok"}, StateUnhealthy},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := StateFromDetail(tc.detail); got != tc.want {
				t.Fatalf("StateFromDetail=%s， want %s", got, tc.want)
			}
		})
	}
}

func TestTrackerTransitionsOnlyAfterRound(t *testing.T) {
	tr := NewTracker()
	// 首轮结论：全过 -> Ready。
	st := tr.Observe(RoundReport{Round: 1, Checks: map[string]string{"db": "ok", "cache": "ok", "mq": "ok"}})
	if st != StateReady || tr.State() != StateReady {
		t.Fatalf("首轮全过应到 ready，Observe=%s State=%s", st, tr.State())
	}
	if tr.Round() != 1 {
		t.Fatalf("轮数应为 1，实为 %d", tr.Round())
	}
	// 运行期一次超时 -> Unhealthy（可恢复，且不会回到 Unknown）。
	st = tr.Observe(RoundReport{Round: 2, Checks: map[string]string{"db": "timeout", "cache": "ok", "mq": "ok"}})
	if st != StateUnhealthy || tr.State() != StateUnhealthy {
		t.Fatalf("第二轮超时应到 unhealthy，实为 %s", tr.State())
	}
	// 恢复 -> Ready。
	st = tr.Observe(RoundReport{Round: 3, Checks: map[string]string{"db": "ok", "cache": "ok", "mq": "ok"}})
	if st != StateReady {
		t.Fatalf("恢复后应回到 ready，实为 %s", st)
	}
}

func TestStateReadyPredicate(t *testing.T) {
	if StateUnknown.Ready() || StateUnhealthy.Ready() {
		t.Fatal("unknown/unhealthy 都不应判定为 Ready")
	}
	if !StateReady.Ready() {
		t.Fatal("ready 必须判定为 Ready")
	}
	if !StateUnknown.Valid() || !StateReady.Valid() || !StateUnhealthy.Valid() || State("bogus").Valid() {
		t.Fatal("Valid 枚举判定错误")
	}
}
