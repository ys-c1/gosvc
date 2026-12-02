package idem

import (
	"bytes"
	"testing"
	"time"

	"gosvc/internal/model"
)

func TestDoReusesSuccess(t *testing.T) {
	s := New(time.Minute)
	calls := 0
	fn := func() *model.Resp {
		calls++
		return &model.Resp{Code: 200, Body: []byte("ok")}
	}
	r1, hit1 := s.Do("k", fn)
	r2, hit2 := s.Do("k", fn)
	if hit1 || !hit2 {
		t.Fatalf("首次 hit=%v 应为 false，二次 hit=%v 应为 true", hit1, hit2)
	}
	if calls != 1 {
		t.Fatalf("成功响应应只执行一次，实际执行 %d 次", calls)
	}
	if r1.Code != 200 || r2.Code != 200 || !bytes.Equal(r2.Body, []byte("ok")) {
		t.Fatalf("复用响应内容不符: %+v %+v", r1, r2)
	}
}

func TestDoDoesNotCacheErrorResponses(t *testing.T) {
	for _, code := range []int{400, 401, 429, 500, 503} {
		s := New(time.Minute)
		calls := 0
		fn := func() *model.Resp {
			calls++
			if calls == 1 {
				return &model.Resp{Code: code, Body: []byte("err")}
			}
			return &model.Resp{Code: 200, Body: []byte("recovered")}
		}
		r1, hit1 := s.Do("k", fn)
		r2, hit2 := s.Do("k", fn)
		if hit1 || hit2 {
			t.Fatalf("码 %d 的错误响应不应被缓存：hit1=%v hit2=%v", code, hit1, hit2)
		}
		if calls != 2 {
			t.Fatalf("码 %d：错误后同键重试应重新执行（calls=%d）", code, calls)
		}
		if r1.Code != code || r2.Code != 200 || string(r2.Body) != "recovered" {
			t.Fatalf("码 %d：重试结果不符 r1=%d r2=%+v", code, r1.Code, r2)
		}
	}
}

func TestDoTTLExpiry(t *testing.T) {
	s := New(20 * time.Millisecond)
	calls := 0
	fn := func() *model.Resp {
		calls++
		return &model.Resp{Code: 200}
	}
	_, _ = s.Do("k", fn)
	time.Sleep(40 * time.Millisecond)
	_, hit := s.Do("k", fn)
	if hit || calls != 2 {
		t.Fatalf("TTL 过期后应重新执行：hit=%v calls=%d", hit, calls)
	}
}
