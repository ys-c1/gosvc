package idem

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gosvc/internal/model"
)

func okResp(body string) *model.Resp {
	return &model.Resp{Code: 200, Body: []byte(body)}
}

// 等待键达到期望逻辑状态，超时返回 false。
func waitStatus(t *testing.T, s *Store, key string, want State, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if got, ok := s.Status(key); ok && got == want {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	got, ok := s.Status(key)
	t.Logf("waitStatus key=%s want=%s got=%v ok=%v", key, want, got, ok)
	return false
}

func TestStateLabels(t *testing.T) {
	cases := map[State][2]string{
		StateAbsent:  {"absent", "空"},
		StatePending: {"pending", "占位"},
		StateDone:    {"done", "有结果"},
		StateExpired: {"expired", "已过期"},
	}
	for st, want := range cases {
		if st.String() != want[0] || st.Label() != want[1] {
			t.Fatalf("状态标签错误: %v -> %q/%q, want %q/%q", st, st.String(), st.Label(), want[0], want[1])
		}
	}
}

func TestDoneReuseAndBodyCopy(t *testing.T) {
	s := New(time.Minute)
	req := &model.Resp{Code: 200, Body: []byte("paid-1")}
	r1, hit1 := s.Do("k", func() *model.Resp { return req })
	if hit1 {
		t.Fatalf("首次应是 owner（hit=false），实为 hit=%v", hit1)
	}
	if r1.Code != 200 || string(r1.Body) != "paid-1" {
		t.Fatalf("首次响应错误: %+v", r1)
	}
	r2, hit2 := s.Do("k", func() *model.Resp {
		t.Fatal("有结果后不应再执行 fn")
		return nil
	})
	if !hit2 || r2.Code != 200 || string(r2.Body) != "paid-1" {
		t.Fatalf("第二次应命中缓存: hit=%v resp=%+v", hit2, r2)
	}
	// 修改缓存副本不得污染表内响应。
	r2.Body[0] = 'X'
	r3, _ := s.Do("k", func() *model.Resp { return nil })
	if string(r3.Body) != "paid-1" {
		t.Fatalf("响应副本隔离失败: %q", r3.Body)
	}
	if st, ok := s.Status("k"); !ok || st != StateDone {
		t.Fatalf("完成后状态应为 done: st=%v ok=%v", st, ok)
	}
}

// TestConcurrentCoalesce 表驱动覆盖题目点名的并发度 2 与 16（另加 4/8）：
// 同键 C 个并发请求只能触发一次业务，且每个请求都拿到完整非空结果。
func TestConcurrentCoalesce(t *testing.T) {
	for _, c := range []int{2, 4, 8, 16} {
		t.Run("C="+strconv.Itoa(c), func(t *testing.T) {
			s := NewConfig(Config{ResultTTL: time.Minute, PendingTTL: time.Second})
			var runs int64
			var empty int64
			var hits int64
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := 0; i < c; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					r, hit := s.Do("same-key", func() *model.Resp {
						atomic.AddInt64(&runs, 1)
						time.Sleep(15 * time.Millisecond)
						return okResp("paid-same-key")
					})
					if hit {
						atomic.AddInt64(&hits, 1)
					}
					if r == nil || r.Code != 200 || len(r.Body) == 0 || string(r.Body) != "paid-same-key" {
						atomic.AddInt64(&empty, 1)
						t.Errorf("并发请求拿到异常响应: %+v hit=%v", r, hit)
					}
				}()
			}
			close(start)
			wg.Wait()
			if got := atomic.LoadInt64(&runs); got != 1 {
				t.Fatalf("业务应只执行 1 次，实为 %d（并发度 %d）", got, c)
			}
			if got := atomic.LoadInt64(&empty); got != 0 {
				t.Fatalf("空响应应为 0，实为 %d（并发度 %d）", got, c)
			}
			if got := atomic.LoadInt64(&hits); got != int64(c-1) {
				t.Fatalf("应只有 1 个 owner、%d 个缓存命中，实为 hits=%d", c-1, got)
			}
			if st, ok := s.Status("same-key"); !ok || st != StateDone {
				t.Fatalf("最终状态应为 done: %v %v", st, ok)
			}
		})
	}
}

// TestFailedBusinessRollsBackPlaceholder：nil 与 5xx 都使 P → 空，键可重试。
func TestFailedBusinessRollsBackPlaceholder(t *testing.T) {
	s := New(time.Minute)
	var tries int64
	r, hit := s.Do("fail-key", func() *model.Resp {
		atomic.AddInt64(&tries, 1)
		return nil
	})
	if hit || r.Code != 500 {
		t.Fatalf("nil 业务应返回 500 且非命中: %+v hit=%v", r, hit)
	}
	if st, ok := s.Status("fail-key"); ok {
		t.Fatalf("失败后占位应回退到空，仍存在: st=%v", st)
	}
	r, _ = s.Do("fail-key", func() *model.Resp {
		atomic.AddInt64(&tries, 1)
		return &model.Resp{Code: 503, Body: []byte("boom")}
	})
	if r.Code != 503 {
		t.Fatalf("5xx 应原样返回: %+v", r)
	}
	if _, ok := s.Status("fail-key"); ok {
		t.Fatal("5xx 后占位也应回退到空")
	}
	r, _ = s.Do("fail-key", func() *model.Resp {
		atomic.AddInt64(&tries, 1)
		return okResp("recovered")
	})
	if r.Code != 200 || string(r.Body) != "recovered" {
		t.Fatalf("回退后应能重试成功: %+v", r)
	}
	if got := atomic.LoadInt64(&tries); got != 3 {
		t.Fatalf("三次尝试各执行一次 fn，实为 %d", got)
	}
}

// TestStalePendingTimeoutReclaims：占位超时（测试用 120ms 等价于实验的 2s）
// 后逻辑状态变 expired，新请求可认领并完成；卡死的旧 owner 结果因 CAS 失败不发布。
func TestStalePendingTimeoutReclaims(t *testing.T) {
	s := NewConfig(Config{ResultTTL: time.Minute, PendingTTL: 120 * time.Millisecond})
	key := "stale-key"
	releaseHung := make(chan struct{})
	ownerGot := make(chan *model.Resp, 1)
	go func() {
		r, _ := s.Do(key, func() *model.Resp {
			<-releaseHung // 模拟认领者在业务第一步后卡死/崩溃未收尾
			return okResp("late-owner")
		})
		ownerGot <- r
	}()
	if !waitStatus(t, s, key, StatePending, time.Second) {
		t.Fatal("旧 owner 应先留下占位")
	}
	if !waitStatus(t, s, key, StateExpired, 2*time.Second) {
		t.Fatal("占位超过 PendingTTL 应派生为 expired")
	}

	var goodRuns int64
	r, hit := s.Do(key, func() *model.Resp {
		atomic.AddInt64(&goodRuns, 1)
		return okResp("after-timeout")
	})
	if hit || r.Code != 200 || string(r.Body) != "after-timeout" {
		t.Fatalf("超时后重试应成为新 owner 并拿到结果: hit=%v resp=%+v", hit, r)
	}
	if got := atomic.LoadInt64(&goodRuns); got != 1 {
		t.Fatalf("超时后健康业务应执行 1 次，实为 %d", got)
	}
	if st, ok := s.Status(key); !ok || st != StateDone {
		t.Fatalf("重试完成后应为 done: %v %v", st, ok)
	}

	close(releaseHung)
	select {
	case late := <-ownerGot:
		if string(late.Body) != "late-owner" {
			t.Fatalf("旧 owner 应拿到自己的返回值: %+v", late)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("旧 owner 未在放行后退出")
	}
	// 表内结果必须是重试者发布的，而不是 CAS 失败的旧结果。
	cached, hit := s.Do(key, func() *model.Resp { return okResp("never") })
	if !hit || string(cached.Body) != "after-timeout" {
		t.Fatalf("CAS 失权的旧结果不得覆盖新结果: hit=%v body=%q", hit, cached.Body)
	}
}

// TestTimeoutReapWakesWaiters：占位期间到达的等待者在超时回收后
// 必须被唤醒并拿到重试 wave 的完整结果，而不是永久阻塞或读到空响应。
func TestTimeoutReapWakesWaiters(t *testing.T) {
	s := NewConfig(Config{ResultTTL: time.Minute, PendingTTL: 100 * time.Millisecond})
	key := "waiter-timeout-key"
	releaseHung := make(chan struct{})
	go func() {
		_, _ = s.Do(key, func() *model.Resp { <-releaseHung; return okResp("late") })
	}()
	if !waitStatus(t, s, key, StatePending, time.Second) {
		t.Fatal("应进入占位")
	}

	var waveRuns int64
	waveFn := func() *model.Resp {
		atomic.AddInt64(&waveRuns, 1)
		time.Sleep(10 * time.Millisecond)
		return okResp("wave-result")
	}

	waiterOut := make(chan *model.Resp, 2)
	for i := 0; i < 2; i++ {
		go func() {
			r, _ := s.Do(key, waveFn)
			waiterOut <- r
		}()
	}
	time.Sleep(30 * time.Millisecond) // 确保两个等待者都 park 在旧占位上

	if !waitStatus(t, s, key, StateExpired, 2*time.Second) {
		t.Fatal("应超时为 expired")
	}
	retryOut := make(chan *model.Resp, 1)
	go func() {
		r, _ := s.Do(key, waveFn)
		retryOut <- r
	}()

	for i := 0; i < 2; i++ {
		select {
		case r := <-waiterOut:
			if r == nil || r.Code != 200 || string(r.Body) != "wave-result" {
				t.Fatalf("超时唤醒的等待者拿到异常响应: %+v", r)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("等待者在占位超时后未被唤醒")
		}
	}
	select {
	case r := <-retryOut:
		if r.Code != 200 || string(r.Body) != "wave-result" {
			t.Fatalf("重试请求响应异常: %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("重试请求未完成")
	}
	if got := atomic.LoadInt64(&waveRuns); got != 1 {
		t.Fatalf("超时后的重试 wave 中业务只能执行 1 次，实为 %d", got)
	}
	close(releaseHung)
}

// TestDoneTTLExpiryReexecutes：有结果超过结果 TTL → expired → 重新执行。
func TestDoneTTLExpiryReexecutes(t *testing.T) {
	s := NewConfig(Config{ResultTTL: 80 * time.Millisecond, PendingTTL: time.Second})
	var runs int64
	r1, _ := s.Do("ttl-key", func() *model.Resp {
		atomic.AddInt64(&runs, 1)
		return okResp("v1")
	})
	if string(r1.Body) != "v1" {
		t.Fatalf("首次响应错误: %+v", r1)
	}
	if !waitStatus(t, s, "ttl-key", StateExpired, time.Second) {
		t.Fatal("结果 TTL 到期应派生 expired")
	}
	r2, hit := s.Do("ttl-key", func() *model.Resp {
		atomic.AddInt64(&runs, 1)
		return okResp("v2")
	})
	if hit || string(r2.Body) != "v2" {
		t.Fatalf("过期后应重新执行并返回 v2: hit=%v resp=%+v", hit, r2)
	}
	if got := atomic.LoadInt64(&runs); got != 2 {
		t.Fatalf("两次执行应为 2，实为 %d", got)
	}
}

// TestLenReapsExpired 验证 Len 会回收过期行且不泄漏等待者。
func TestLenReapsExpired(t *testing.T) {
	s := NewConfig(Config{ResultTTL: 50 * time.Millisecond, PendingTTL: 50 * time.Millisecond})
	_, _ = s.Do("a", func() *model.Resp { return okResp("a") })
	if s.Len() != 1 {
		t.Fatalf("未过期时 Len 应为 1，实为 %d", s.Len())
	}
	time.Sleep(120 * time.Millisecond)
	if s.Len() != 0 {
		t.Fatalf("过期回收后 Len 应为 0，实为 %d", s.Len())
	}
}
