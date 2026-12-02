package idem

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gosvc/internal/model"
)

// 同键并发：fn 只能执行一次，其余请求必须复用结果。
// 旧实现（查询在锁内、执行与回写在锁外）在此用例下 fn 会被执行 c 次。
func TestDoSameKeyExecutesOnce(t *testing.T) {
	s := New(time.Minute)
	const c = 100
	var execs int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < c; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			resp, _ := s.Do("k", func() *model.Resp {
				atomic.AddInt64(&execs, 1)
				time.Sleep(2 * time.Millisecond)
				return &model.Resp{Code: 201, Body: []byte("created")}
			})
			if resp.Code != 201 || string(resp.Body) != "created" {
				t.Errorf("unexpected resp: %+v", resp)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := atomic.LoadInt64(&execs); got != 1 {
		t.Fatalf("fn 执行了 %d 次，同键应只执行 1 次", got)
	}
	if n := s.Len(); n != 1 {
		t.Fatalf("缓存应有 1 条，实为 %d", n)
	}
}

func TestDoDistinctKeysBothExecute(t *testing.T) {
	s := New(time.Minute)
	var n int64
	var wg sync.WaitGroup
	for _, k := range []string{"a", "b"} {
		k := k
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Do(k, func() *model.Resp {
				atomic.AddInt64(&n, 1)
				return &model.Resp{Code: 200, Body: []byte(k)}
			})
		}()
	}
	wg.Wait()
	if n != 2 || s.Len() != 2 {
		t.Fatalf("不同键应各执行一次：exec=%d cache=%d", n, s.Len())
	}
}

// fn panic 时不能污染缓存，等待者应拿到 500 而不是永久阻塞。
func TestDoPanicDoesNotPoisonOrDeadlock(t *testing.T) {
	s := New(time.Minute)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		s.Do("k", func() *model.Resp { panic("boom") })
	}()
	<-done
	s.mu.Lock()
	_, inflight := s.inflight["k"]
	_, cached := s.m["k"]
	s.mu.Unlock()
	if inflight || cached {
		t.Fatalf("panic 后不应留下 inflight/cache：inflight=%v cached=%v", inflight, cached)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		resp, hit := s.Do("k", func() *model.Resp { return &model.Resp{Code: 200} })
		if resp.Code != 200 || hit {
			t.Errorf("panic 后同键应可重新执行：code=%d hit=%v", resp.Code, hit)
		}
	}()
	wg.Wait()
}

// 调用方修改返回体不能影响缓存内的副本。
func TestDoReturnsIsolatedCopy(t *testing.T) {
	s := New(time.Minute)
	r1, _ := s.Do("k", func() *model.Resp { return &model.Resp{Code: 200, Body: []byte("abc")} })
	r1.Body[0] = 'X'
	r2, hit := s.Do("k", func() *model.Resp { return &model.Resp{Code: 200} })
	if !hit || string(r2.Body) != "abc" {
		t.Fatalf("缓存被调用方改动：hit=%v body=%q", hit, r2.Body)
	}
}
