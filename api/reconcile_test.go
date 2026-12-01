package api

import (
	"fmt"
	"sort"
	"testing"
	"time"
)

// 对账仿真：每 10 秒来一批料，每批 60 秒后重试一次，周期末对账。
// 统计重复扣费次数（同键实际执行超过一次）与对账时查不到键的批数。
type reconResult struct {
	batches   int // 来料批数
	charges   int // 实际扣费次数
	dups      int // 重复扣费次数 = charges - batches
	reconMiss int // 对账时查不到键的批数
}

func simulateRecon(t *testing.T, period, ttl time.Duration) reconResult {
	t.Helper()
	const stepSec = 10   // 每 10 秒一批
	const retrySec = 60  // 隔一分钟重试
	periodSec := int64(period / time.Second)

	app, err := New(Options{RatePerSec: 100, IdemTTL: int(ttl / time.Second), Tokens: map[string]string{"t-demo": "acme"}})
	if err != nil {
		t.Fatal(err)
	}
	charges := 0
	app.Router.Add("POST", "/orders/:id/pay", func(c *Ctx) { charges++ })

	cur := time.Unix(0, 0)
	app.Idem.SetClock(func() time.Time { return cur })

	type ev struct {
		at  int64
		key string
	}
	var events []ev
	for ts := int64(0); ts < periodSec; ts += stepSec {
		key := fmt.Sprintf("batch-%d", ts)
		events = append(events, ev{ts, key}, ev{ts + retrySec, key}) // 到料与一分钟后的重试
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].at < events[j].at })

	batches := 0
	seen := map[string]bool{}
	for _, e := range events {
		if e.at > periodSec {
			break // 对账时点之后的事件属于下一周期
		}
		cur = time.Unix(e.at, 0)
		if !seen[e.key] {
			seen[e.key] = true
			batches++
		}
		app.ServeIdempotent(e.key, &Req{Method: "POST", Path: "/orders/" + e.key + "/pay", Token: "t-demo"})
	}

	// 周期末对账：每批来料都要能追溯到当时的幂等键。
	cur = time.Unix(periodSec, 0)
	miss := 0
	for key := range seen {
		if _, ok := app.Idem.Lookup(key); !ok {
			miss++
		}
	}
	return reconResult{batches: batches, charges: charges, dups: charges - batches, reconMiss: miss}
}

// 四组：对账周期 {十分钟, 一小时} × 存活时间 {三十秒, 九十秒}。
func TestReconcileGroups(t *testing.T) {
	groups := []struct {
		period, ttl time.Duration
		wantDupsMin int // 重复扣费次数下界
		wantMiss    bool
	}{
		{10 * time.Minute, 30 * time.Second, 2, true},
		{10 * time.Minute, 90 * time.Second, 0, true},
		{time.Hour, 30 * time.Second, 2, true},
		{time.Hour, 90 * time.Second, 0, true},
	}
	for _, g := range groups {
		r := simulateRecon(t, g.period, g.ttl)
		t.Logf("周期=%v 存活=%v 批数=%d 扣费=%d 重复=%d 对账缺键=%d",
			g.period, g.ttl, r.batches, r.charges, r.dups, r.reconMiss)
		if r.dups < g.wantDupsMin {
			t.Errorf("周期=%v 存活=%v 重复扣费 %d 次，预期至少 %d 次", g.period, g.ttl, r.dups, g.wantDupsMin)
		}
		if g.wantDupsMin == 0 && r.dups != 0 {
			t.Errorf("周期=%v 存活=%v 不应有重复扣费，实为 %d 次", g.period, g.ttl, r.dups)
		}
		if (r.reconMiss > 0) != g.wantMiss {
			t.Errorf("周期=%v 存活=%v 对账缺键=%d，与预期不符", g.period, g.ttl, r.reconMiss)
		}
		if r.dups > 1 {
			t.Logf("偏差明细：周期=%v 存活=%v 应扣=%d 实扣=%d 次数偏差=%+d",
				g.period, g.ttl, r.batches, r.charges, r.dups)
		}
	}
}
