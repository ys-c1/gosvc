package idgen

import (
	"testing"
	"time"
)

// fakeClock 是可回拨的毫秒时钟，sleep 直接推进时间，测试不真等。
type fakeClock struct {
	ms int64
}

func (c *fakeClock) Now() time.Time        { return time.UnixMilli(c.ms) }
func (c *fakeClock) Sleep(d time.Duration) { c.ms += int64(d / time.Millisecond) }

const (
	baseMS   = 1_000_000 // 与模拟脚本一致的水位基准
	perMS    = 1         // R=1000/s 即每毫秒 1 号
	uptimeMS = 6_000     // 回拨前已发 6 秒
	runMS    = 14_000
)

// issue 按固定速率跑 runMS 毫秒，t=uptimeMS 时回拨 dMS，返回重复号数与阻塞时长。
func issue(t *testing.T, wait bool, dMS int64) (dup int, blocked time.Duration) {
	t.Helper()
	c := &fakeClock{ms: baseMS}
	g := New(wait, c.Now, c.Sleep)
	seen := map[int64]bool{}
	rolled := false
	for i := 0; i < runMS; i++ {
		if !rolled && i >= uptimeMS {
			c.ms -= dMS
			rolled = true
		}
		id, b, err := g.Next()
		if err != nil {
			t.Fatal(err)
		}
		blocked += b
		if seen[id] {
			dup++
		}
		seen[id] = true
		c.ms += perMS
	}
	return dup, blocked
}

// 重复量 = 回拨时长 × 发号速率；等待时为 0，代价是阻塞同样时长。
func TestRollbackOverlapEqualsRateTimesDuration(t *testing.T) {
	cases := []struct{ dMS, wantDup int64 }{
		{500, 500},    // 0.5s × 1000/s
		{1_000, 1000}, // 1s   × 1000/s
		{2_000, 2000}, // 2s   × 1000/s
		{5_000, 5000}, // 5s   × 1000/s
	}
	for _, c := range cases {
		dup, _ := issue(t, false, c.dMS)
		if int64(dup) != c.wantDup {
			t.Errorf("回拨 %dms 无等待重复=%d，期望 D×R=%d", c.dMS, dup, c.wantDup)
		}
		dupW, blocked := issue(t, true, c.dMS)
		if dupW != 0 {
			t.Errorf("回拨 %dms 等待仍重复=%d", c.dMS, dupW)
		}
		if got := int64(blocked / time.Millisecond); got != c.dMS {
			t.Errorf("回拨 %dms 等待阻塞=%dms，期望 =D", c.dMS, got)
		}
	}
}

func TestSequenceWithinSameMillisecond(t *testing.T) {
	c := &fakeClock{ms: baseMS}
	g := New(true, c.Now, c.Sleep)
	seen := map[int64]bool{}
	// 时钟停在同毫秒，发 1 万个号，检查序列唯一。
	for i := 0; i < 10_000; i++ {
		id, b, err := g.Next()
		if err != nil {
			t.Fatal(err)
		}
		if b != 0 {
			t.Fatalf("同毫秒发号不应阻塞，blocked=%v", b)
		}
		if seen[id] {
			t.Fatalf("同毫秒撞号 id=%d", id)
		}
		seen[id] = true
	}
}

func TestNoRollbackNoDuplicates(t *testing.T) {
	dup, _ := issue(t, false, 0)
	if dup != 0 {
		t.Fatalf("无回拨不应重复，实为 %d", dup)
	}
}
