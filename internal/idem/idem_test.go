package idem

import (
	"testing"
	"time"

	"gosvc/internal/model"
)

// 可追溯 = 对账时还能查到当时的键。
// 存活时间短于对账周期时必然查不到，不短于周期时必然查得到。
func TestLookupRequiresTTLBeyondPeriod(t *testing.T) {
	period := 10 * time.Minute
	cases := []struct {
		ttl  time.Duration
		want bool
	}{
		{30 * time.Second, false},
		{90 * time.Second, false},
		{period, true},
		{period + time.Minute, true},
	}
	for _, c := range cases {
		cur := time.Unix(0, 0)
		s := New(c.ttl)
		s.SetClock(func() time.Time { return cur })
		s.Do("batch-1", func() *model.Resp { return &model.Resp{Code: 200, Body: []byte("paid")} })
		cur = cur.Add(period) // 推进到对账时点
		_, ok := s.Lookup("batch-1")
		if ok != c.want {
			t.Errorf("ttl=%v 对账时点 Lookup 应为 %v，实为 %v", c.ttl, c.want, ok)
		}
	}
}

// 下界由对账周期决定，上界由键数量与内存预算决定，两界方向相反。
func TestTTLRange(t *testing.T) {
	const (
		rate  = 100.0              // 每秒 100 个键
		keyB  = 256.0              // 单键含响应约 256 字节
		memMB = 64.0 * 1024 * 1024 // 64 MiB 预算
	)
	lo10, hi10, ok10 := TTLRange(10*time.Minute, rate, keyB, memMB)
	if !ok10 || lo10 != 10*time.Minute || hi10 <= lo10 {
		t.Fatalf("十分钟周期应得非空区间：lo=%v hi=%v ok=%v", lo10, hi10, ok10)
	}
	// 上界 = 内存/(速率*单键占用) = 64MiB/(100*256) ≈ 2621.44s
	if lo, hi := 2621*time.Second, 2622*time.Second; hi10 < lo || hi10 > hi {
		t.Fatalf("上界应落在 [%v, %v]，实为 %v", lo, hi, hi10)
	}

	// 对账周期延长到一小时，区间整体右移：下界越过原上界，区间变空。
	lo60, hi60, ok60 := TTLRange(time.Hour, rate, keyB, memMB)
	if lo60 != time.Hour || hi60 != hi10 {
		t.Fatalf("上界与周期无关、下界随周期右移：lo=%v hi=%v", lo60, hi60)
	}
	if ok60 {
		t.Fatalf("一小时周期下 %v > %v，区间应为空", lo60, hi60)
	}

	// 加大内存预算后上界右移，区间重新变非空。
	if _, hi, ok := TTLRange(time.Hour, rate, keyB, 2*memMB); !ok || hi <= time.Hour {
		t.Fatalf("预算翻倍后区间应变非空：hi=%v ok=%v", hi, ok)
	}
}
