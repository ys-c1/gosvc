package mw_test

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"gosvc/internal/model"
	"gosvc/internal/mw"
)

// memTaker 是 Taker 的内存实现：容量固定、不放回令牌，仅用于测试聚合上限。
type memTaker struct {
	mu     sync.Mutex
	left   int
	failed bool
}

func (m *memTaker) Take(tenant string) (bool, error) {
	if m.failed {
		return false, errors.New("共享计数不可达")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.left <= 0 {
		return false, nil
	}
	m.left--
	return true, nil
}

func passthrough(count *int64) model.Handler {
	return func(c *model.Ctx) {
		atomic.AddInt64(count, 1)
		c.Resp.Body = []byte("ok")
	}
}

func newCtx(tenant string) *model.Ctx {
	return model.NewCtx(&model.Req{Method: "POST", Path: "/x", Tenant: tenant})
}

// 本机计数：N 个独立实例、每机满桶 perSec，突发聚合放行必然为 N×perSec。
func TestLocalBurstAggregateIsNxPerSec(t *testing.T) {
	const perSec = 100
	for _, n := range []int{3, 12} {
		hs := make([]model.Handler, n)
		var passed int64
		for i := range hs {
			hs[i] = mw.RateLimit(perSec)(passthrough(&passed))
		}
		for r := 0; r < perSec; r++ { // 每轮向每台各发一个，不等待，桶不回填
			for i := 0; i < n; i++ {
				hs[i](newCtx("acme"))
			}
		}
		want := int64(n * perSec)
		// 浮点回填会有毫秒级抖动，放宽 n 个许可。
		if passed < want-int64(n) || passed > want+int64(n) {
			t.Fatalf("N=%d 突发聚合放行=%d，期望≈%d", n, passed, want)
		}
		t.Logf("N=%d：聚合放行=%d = %d × %d", n, passed, n, perSec)
	}
}

// 共享计数：N 个独立实例 + 一个集群级上限，无论多少突发，聚合放行不超过上限。
func TestSharedCapBoundsAggregate(t *testing.T) {
	const perSec = 100
	for _, n := range []int{3, 12} {
		shared := &memTaker{left: perSec}
		var passed int64
		hs := make([]model.Handler, n)
		for i := range hs {
			hs[i] = mw.RateLimitCluster(perSec, shared)(passthrough(&passed))
		}
		for r := 0; r < perSec*4; r++ {
			for i := 0; i < n; i++ {
				hs[i](newCtx("acme"))
			}
		}
		if passed > int64(perSec) {
			t.Fatalf("N=%d 共享上限被突破：放行=%d 上限=%d", n, passed, perSec)
		}
		t.Logf("N=%d：聚合放行=%d ≤ 上限=%d", n, passed, perSec)
	}
}

// 共享计数不可达时应 fail-closed。
func TestSharedCapFailsClosed(t *testing.T) {
	shared := &memTaker{left: 1e9, failed: true}
	var passed int64
	h := mw.RateLimitCluster(100, shared)(passthrough(&passed))
	h(newCtx("acme"))
	if passed != 0 {
		t.Fatalf("共享计数故障时应拒绝，实际放行 %d", passed)
	}
}
