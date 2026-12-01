package idem

import (
	"testing"
	"time"

	"gosvc/internal/model"
)

// idemStore 是三套实现共同满足的最小行为面。
type idemStore interface {
	Do(key string, fn func() *model.Resp) (*model.Resp, bool)
	Len() int
}

func mkResp() *model.Resp { return &model.Resp{Code: 200, Body: []byte("paid")} }

// driveReuse 验证同键只执行一次、命中复用响应体副本。
func driveReuse(t *testing.T, s idemStore) {
	t.Helper()
	calls := 0
	fn := func() *model.Resp { calls++; return mkResp() }

	r1, hit1 := s.Do("k1", fn)
	r2, hit2 := s.Do("k1", fn)
	if hit1 || !hit2 {
		t.Fatalf("第二次应命中：hit1=%v hit2=%v", hit1, hit2)
	}
	if calls != 1 {
		t.Fatalf("fn 应只执行一次，实为 %d", calls)
	}
	if r1.Code != 200 || string(r2.Body) != "paid" {
		t.Fatalf("响应复用错误：%+v %+v", r1, r2)
	}
	// 命中返回的是副本，改它不应污染缓存。
	r2.Body[0] = 'X'
	r3, _ := s.Do("k1", fn)
	if string(r3.Body) != "paid" {
		t.Fatalf("缓存被返回值污染：%q", r3.Body)
	}
}

// driveTTL 用虚拟时钟验证过期后重新执行、Len 归零。
func driveTTL(t *testing.T, clk *Clock, s idemStore, ttl time.Duration) {
	t.Helper()
	calls := 0
	fn := func() *model.Resp { calls++; return mkResp() }

	_, hit := s.Do("k", fn)
	if hit {
		t.Fatal("首次不应命中")
	}
	clk.Add(ttl) // 恰好到期边界：now-at == ttl，仍算有效
	if got := s.Len(); got != 1 {
		t.Fatalf("到期边界前应保留 1 条，实为 %d", got)
	}
	clk.Add(1) // 越过边界
	if _, hit := s.Do("k", fn); hit {
		t.Fatal("过期后不应命中")
	}
	if calls != 2 {
		t.Fatalf("过期后应重新执行 fn，calls=%d", calls)
	}
	if got := s.Len(); got != 1 {
		t.Fatalf("过期清理后应剩 1 条，实为 %d", got)
	}
}

func TestStoreReuse(t *testing.T) {
	driveReuse(t, New(60*time.Second))
}

func TestStoreTTL(t *testing.T) {
	clk := NewVirtualClock(0)
	driveTTL(t, clk, NewWithClock(10*time.Second, clk), 10*time.Second)
}

func TestShardReuse(t *testing.T) {
	driveReuse(t, NewShard(60*time.Second, 10*time.Second, 8))
}

func TestShardTTL(t *testing.T) {
	clk := NewVirtualClock(0)
	s := NewShardWithClock(10*time.Second, 3*time.Second, 4, clk)
	driveTTL(t, clk, s, 10*time.Second)
}

func TestShardScanAmortization(t *testing.T) {
	clk := NewVirtualClock(0)
	ttl := 10 * time.Second
	scanEvery := 2 * time.Second
	s := NewShardWithClock(ttl, scanEvery, 4, clk)

	// 预填 100 个键，落在不同桶。
	for i := 0; i < 100; i++ {
		key := "key-" + itoa(i)
		s.Do(key, mkResp)
	}
	if s.Len() != 100 {
		t.Fatalf("预填后应有 100 条，实为 %d", s.Len())
	}
	// 时间推进到全部过期，随后的操作应惰性触发各桶扫描并清干净。
	clk.Add(ttl + 1)
	// 每个桶至多被扫一次（4 桶），且只在落到该桶的操作上触发。
	for i := 0; i < 100; i++ {
		s.Do("probe-"+itoa(i), mkResp)
	}
	if got := s.Len(); got != 100 {
		t.Fatalf("旧键全部过期后应只剩 100 个探针，实为 %d", got)
	}
	if s.Scans() > int64(s.ShardCount())*2 {
		t.Fatalf("扫描触发次数异常：scans=%d shards=%d", s.Scans(), s.ShardCount())
	}
	if s.ScanSteps() == 0 {
		t.Fatal("应实际发生过桶内遍历")
	}
}

func TestShardCountRoundsToPow2(t *testing.T) {
	if got := NewShard(time.Minute, time.Second, 5).ShardCount(); got != 8 {
		t.Fatalf("5 应向上取整到 8，实为 %d", got)
	}
	if got := NewShard(time.Minute, time.Second, 8).ShardCount(); got != 8 {
		t.Fatalf("8 应保持 8，实为 %d", got)
	}
}

func TestHeapReuse(t *testing.T) {
	driveReuse(t, NewHeap(60*time.Second))
}

func TestHeapTTL(t *testing.T) {
	clk := NewVirtualClock(0)
	driveTTL(t, clk, NewHeapWithClock(10*time.Second, clk), 10*time.Second)
}

func TestHeapEvictOrderAndOverwrite(t *testing.T) {
	clk := NewVirtualClock(0)
	ttl := 10 * time.Second
	s := NewHeapWithClock(ttl, clk)

	s.Do("a", mkResp)
	clk.Add(5 * time.Second)
	s.Do("b", mkResp)        // b 更年轻
	s.Put("a", mkResp())     // 覆盖 a：旧槽应被标记死槽
	clk.Add(6 * time.Second) // 现在 t=11：旧 a 已过期，b 还有 4s，新 a 还有 9s

	// 读 b（有效）会顺带 evict 堆顶的旧 a 死槽，但不能误删新 a。
	if _, hit := s.Do("b", mkResp); !hit {
		t.Fatal("b 仍在 TTL 内应命中")
	}
	if _, hit := s.Do("a", mkResp); !hit {
		t.Fatal("覆盖后的 a 应命中，旧槽不能误删新槽")
	}
	if got := s.Len(); got != 2 {
		t.Fatalf("应保留 a,b 两条，实为 %d", got)
	}
	clk.Add(ttl) // 全部过期
	if got := s.Len(); got != 0 {
		t.Fatalf("全部过期后应为 0，实为 %d", got)
	}
	if s.Evicts() == 0 {
		t.Fatal("应发生过堆顶过期弹出")
	}
}

// itoa 避免引入 strconv 造成的测试噪音。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
