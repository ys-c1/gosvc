package ratelimit

import (
	"errors"
	"testing"
	"time"
)

func TestValidateDims(t *testing.T) {
	cases := []struct {
		dims []string
		ok   bool
	}{
		{[]string{DimTenant}, true},
		{[]string{DimTenant, DimTerminal}, true},
		{[]string{DimTerminal, DimTenant}, true},
		{[]string{DimTenant, DimFingerprint}, true},
		{[]string{DimTerminal}, false},
		{[]string{DimTenant, DimTerminal, DimFingerprint}, false},
		{[]string{DimTenant, "region"}, false},
		{[]string{DimTenant, DimTenant}, false},
	}
	for _, c := range cases {
		err := ValidateDims(c.dims)
		if (err == nil) != c.ok {
			t.Fatalf("dims=%v ok=%v err=%v", c.dims, c.ok, err)
		}
	}
}

func TestKey(t *testing.T) {
	k, err := Key([]string{DimTenant, DimTerminal}, "acme", "dev-1", "fp-9")
	if err != nil {
		t.Fatal(err)
	}
	if k != "t:acme\x00s:dev-1" {
		t.Fatalf("键=%q", k)
	}
	if _, err := Key([]string{DimTenant}, "", "", ""); !errors.Is(err, ErrNoTenant) {
		t.Fatalf("缺租户应报错，实为 %v", err)
	}
	if _, err := Key([]string{DimTenant, DimTerminal}, "acme", "", ""); !errors.Is(err, ErrBadKey) {
		t.Fatalf("缺 signed id 应报错，实为 %v", err)
	}
}

func TestBucketCap(t *testing.T) {
	l := New(Config{PerSec: 100, Burst: 2, Cap: 2})
	got := map[Verdict]int{}
	for _, k := range []string{"a", "b", "c", "d"} {
		got[l.Allow(k)]++
	}
	if got[Rejected] != 2 || got[Allowed] != 2 {
		t.Fatalf("上限 2 应放行 2 拒绝 2，实为 %v", got)
	}
}

func TestIdleSweep(t *testing.T) {
	l := New(Config{PerSec: 100, Burst: 2, Cap: 10, Idle: 50 * time.Millisecond})
	for _, k := range []string{"a", "b", "c"} {
		l.Allow(k)
	}
	if l.Len() != 3 {
		t.Fatalf("应建 3 桶，实为 %d", l.Len())
	}
	if n := l.Sweep(time.Now().Add(60 * time.Millisecond)); n != 3 {
		t.Fatalf("应回收 3 桶，实为 %d", n)
	}
	if l.Len() != 0 {
		t.Fatalf("回收后应为 0，实为 %d", l.Len())
	}
}

func TestRefillRate(t *testing.T) {
	l := New(Config{PerSec: 1, Burst: 1, Cap: 1})
	if v := l.Allow("a"); v != Allowed {
		t.Fatalf("首次应放行，实为 %v", v)
	}
	if v := l.Allow("a"); v != Throttled {
		t.Fatalf("容量用尽应挤占，实为 %v", v)
	}
	b := l.buckets["a"]
	b.last = b.last.Add(-2 * time.Second) // 模拟时间流逝
	if v := l.Allow("a"); v != Allowed {
		t.Fatalf("补充后应放行，实为 %v", v)
	}
}
