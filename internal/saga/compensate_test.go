package saga

import (
	"testing"
	"time"

	"gosvc/internal/ledger"
)

const interval = 200 * time.Millisecond

func setup(fault *ledger.Fault) (*ledger.Ledger, string, *ledger.Fault) {
	l := ledger.New(fault)
	l.OpenAccount("acct", 1000)
	// 已扣款 100：账面 900，流水 -100。随后要退款补偿 100。
	if err := l.Debit("acct", 100, "order-1"); err != nil {
		panic(err)
	}
	return l, "order-1", fault
}

// TestNoRecheckLeavesPermanentInconsistency 证明不回查（N=0）：
// 首次补偿失败即放弃，残差永久存在，且必须通过 Alert 强制上报。
func TestNoRecheckLeavesPermanentInconsistency(t *testing.T) {
	l, ref, flt := setup(ledger.NewFaultFirstK(99)) // 永不恢复
	alerts := 0
	c := New(Config{
		Rechecks: 0, Interval: interval,
		Alert: func(Report) { alerts++ },
	})

	rep := c.Refund(l, "acct", 100, ref, flt)

	if rep.OK {
		t.Fatal("N=0 且补偿失败时不应成功")
	}
	if rep.Attempts != 1 {
		t.Fatalf("N=0 只应有 1 次尝试，实为 %d", rep.Attempts)
	}
	if alerts != 1 || !rep.Reported {
		t.Fatalf("补偿失败必须上报，alerts=%d reported=%v", alerts, rep.Reported)
	}
	if actual, expected, diff, _ := l.Reconcile("acct"); diff == 0 {
		t.Fatalf("账面流水应永久不一致：actual=%d expected=%d", actual, expected)
	} else if diff != -100 {
		t.Fatalf("差值应为 -100（流水有退款、账面没退），实为 %d", diff)
	}
}

// TestOneRecheckShrinksWindowToOneInterval 证明加一次回查（N=1）：
// 首次失败、间隔 200ms 后第二次成功，不一致窗口从"永久"缩到一次重试时长。
func TestOneRecheckShrinksWindowToOneInterval(t *testing.T) {
	l, ref, flt := setup(ledger.NewFaultFirstK(1)) // 只失败第 1 次
	c := New(Config{Rechecks: 1, Interval: interval})

	rep := c.Refund(l, "acct", 100, ref, flt)

	if !rep.OK {
		t.Fatalf("第二次补偿应成功，lastErr=%s", rep.LastErr)
	}
	if rep.Attempts != 2 {
		t.Fatalf("应在第 2 次尝试成功，实为 %d", rep.Attempts)
	}
	if rep.Window < interval || rep.Window > interval+150*time.Millisecond {
		t.Fatalf("不一致窗口应约等于一个重试间隔 200ms，实测 %v", rep.Window)
	}
	if _, _, diff, _ := l.Reconcile("acct"); diff != 0 {
		t.Fatalf("恢复后账面流水应一致，残差 %d", diff)
	}
	t.Logf("N=1：窗口实测 %v（约 1×200ms），残差 0", rep.Window)
}

// TestRecheckWindowRelation 反解窗口与次数关系：
// 若第 K 次尝试才成功，窗口 = (K-1)×间隔，与配置的总回查次数无关。
func TestRecheckWindowRelation(t *testing.T) {
	cases := []struct {
		name            string
		rechecks, failK int
		wantAttempts    int
		wantWindow      time.Duration
	}{
		{"N=3，前 3 次失败第 4 次成功", 3, 3, 4, 3 * interval},
		{"N=5，前 3 次失败第 4 次成功", 5, 3, 4, 3 * interval}, // 多配的 2 次回查用不上
		{"N=5，首次即成功", 5, 0, 1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l, ref, flt := setup(ledger.NewFaultFirstK(tc.failK))
			c := New(Config{Rechecks: tc.rechecks, Interval: interval})
			rep := c.Refund(l, "acct", 100, ref, flt)
			if !rep.OK || rep.Attempts != tc.wantAttempts {
				t.Fatalf("OK=%v attempts=%d want=%d", rep.OK, rep.Attempts, tc.wantAttempts)
			}
			if rep.Window < tc.wantWindow || rep.Window > tc.wantWindow+150*time.Millisecond {
				t.Fatalf("窗口应约为 %v，实测 %v", tc.wantWindow, rep.Window)
			}
			t.Logf("%s：尝试 %d 次，窗口实测 %v", tc.name, rep.Attempts, rep.Window)
		})
	}
}
