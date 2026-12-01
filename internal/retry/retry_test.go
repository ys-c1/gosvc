package retry

import (
	"testing"
	"time"
)

func TestDelayTwoTerms(t *testing.T) {
	b := New(Config{Base: 200 * time.Millisecond, Jitter: 0.5}, 7)
	for a := 0; a < 4; a++ {
		exp := 200 * time.Millisecond * time.Duration(int64(1)<<uint(a))
		if got := b.DelayU(a, 0.5); got != exp {
			t.Fatalf("attempt %d 中值应等于指数项 %v，实为 %v", a, exp, got)
		}
		if got := b.DelayU(a, 0); got != exp/2 {
			t.Fatalf("attempt %d 下界应为指数项的一半 %v，实为 %v", a, exp/2, got)
		}
		if got := b.DelayU(a, 1); got != exp*3/2 {
			t.Fatalf("attempt %d 上界应为指数项 1.5 倍 %v，实为 %v", a, exp*3/2, got)
		}
		if got := b.JitterSpan(a); got != exp {
			t.Fatalf("attempt %d 抖动跨度应为 %v，实为 %v", a, exp, got)
		}
	}
}

func TestDelayWithinBand(t *testing.T) {
	for _, j := range []float64{0, 0.1, 0.5, 1} {
		b := New(Config{Base: 800 * time.Millisecond, Jitter: j}, 11)
		for a := 0; a < 5; a++ {
			exp := 800 * time.Millisecond * time.Duration(1<<a)
			for i := 0; i < 200; i++ {
				d := b.Delay(a)
				if d < time.Duration(float64(exp)*(1-j))-time.Millisecond ||
					d > time.Duration(float64(exp)*(1+j))+time.Millisecond {
					t.Fatalf("jitter=%.1f attempt=%d 退避 %v 越出 [%v,%v]", j, a, d,
						time.Duration(float64(exp)*(1-j)), time.Duration(float64(exp)*(1+j)))
				}
			}
		}
	}
}

func TestMaxCapsExponentNotJitter(t *testing.T) {
	// 指数项 100ms、上限 60ms：中值钉在 60ms，区间上下仍各带 10% 抖动。
	b := New(Config{Base: 100 * time.Millisecond, Jitter: 0.1, Max: 60 * time.Millisecond}, 3)
	if got := b.DelayU(0, 0.5); got != 60*time.Millisecond {
		t.Fatalf("中值应被上限钉在 60ms，实为 %v", got)
	}
	if lo := b.DelayU(0, 0); lo != 54*time.Millisecond {
		t.Fatalf("下界应为 54ms，实为 %v", lo)
	}
	if hi := b.DelayU(0, 1); hi != 66*time.Millisecond {
		t.Fatalf("上界应为 66ms（抖动在上限之后施加），实为 %v", hi)
	}
}

func TestExecuteSleepsBackoff(t *testing.T) {
	var slept []time.Duration
	_, err := ExecuteWith(
		Config{Base: 10 * time.Millisecond, Jitter: 0},
		3, 1,
		func(d time.Duration) { slept = append(slept, d) },
		func(a int) error {
			if a < 2 {
				return ErrExhausted
			}
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}
	if len(slept) != len(want) {
		t.Fatalf("应睡 %d 次，实睡 %d 次：%v", len(want), len(slept), slept)
	}
	for i := range want {
		if slept[i] != want[i] {
			t.Fatalf("第 %d 次应睡 %v，实睡 %v", i, want[i], slept[i])
		}
	}
}

func TestExecuteExhausted(t *testing.T) {
	n, err := ExecuteWith(
		Config{Base: time.Millisecond, Jitter: 0.5},
		3, 1,
		func(time.Duration) {},
		func(int) error { return ErrExhausted },
	)
	if n != 3 || err == nil {
		t.Fatalf("应用尽 3 次且报错，实为 n=%d err=%v", n, err)
	}
}

func TestSimulateSpreadGrowsWithJitter(t *testing.T) {
	// 同一 seed 下，抖动越大，第一次重试的到达跨度越宽。
	prev := time.Duration(0)
	for _, j := range []float64{0, 0.1, 0.5} {
		b := New(Config{Base: 200 * time.Millisecond, Jitter: j}, 42)
		wave := SimulateWave(b, 1000, 3)
		ts := append([]time.Duration(nil), wave[0]...)
		sortDurations(ts)
		sp := Spread(ts)
		if j > 0 && sp <= prev {
			t.Fatalf("jitter=%.1f 跨度 %v 未大于前一档 %v", j, sp, prev)
		}
		prev = sp
	}
}

func sortDurations(xs []time.Duration) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j] < xs[j-1]; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}
