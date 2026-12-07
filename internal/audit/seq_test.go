package audit

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSequencerPerEntityMonotonic(t *testing.T) {
	seq, err := NewSequencer(NewMemSeqStore())
	if err != nil {
		t.Fatal(err)
	}

	const goroutines = 16
	const perG = 50
	var wg sync.WaitGroup
	got := map[string][]int64{}
	var mu sync.Mutex
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perG; i++ {
				n, err := seq.Next("order", "hot-1")
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				got["hot-1"] = append(got["hot-1"], n)
				mu.Unlock()
			}
		}()
	}
	// 另一个实体同时发号，不应被热点实体阻塞。
	for i := 0; i < perG; i++ {
		n, err := seq.Next("order", "cold-2")
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		got["cold-2"] = append(got["cold-2"], n)
		mu.Unlock()
	}
	wg.Wait()

	for eid, nums := range got {
		want := goroutines * perG
		if eid == "cold-2" {
			want = perG
		}
		if len(nums) != want {
			t.Fatalf("%s 发号数不对：%d != %d", eid, len(nums), want)
		}
		seen := map[int64]bool{}
		for _, n := range nums {
			if n < 1 || n > int64(want) || seen[n] {
				t.Fatalf("%s 序号不唯一/越界：%d", eid, n)
			}
			seen[n] = true
		}
	}
}

// 故障水位表：第一次 CAS 必冲突（模拟别的副本先把水位推进到 next），第二次放行。
type flakyStore struct {
	*MemSeqStore
	tried bool
}

func (s *flakyStore) CAS(et, eid string, want, next int64) error {
	s.MemSeqStore.mu.Lock()
	defer s.MemSeqStore.mu.Unlock()
	k := key(et, eid)
	if !s.tried {
		s.tried = true
		s.MemSeqStore.m[k] = next // 外部副本抢先推进，制造冲突
		return ErrSeqConflict
	}
	if s.MemSeqStore.m[k] != want {
		return ErrSeqConflict
	}
	s.MemSeqStore.m[k] = next
	return nil
}

func TestSequencerConflictRetry(t *testing.T) {
	store := &flakyStore{MemSeqStore: NewMemSeqStore()}
	seq, err := NewSequencer(store)
	if err != nil {
		t.Fatal(err)
	}
	n, err := seq.Next("order", "e1")
	if err != nil {
		t.Fatalf("冲突后应重试成功：%v", err)
	}
	if n != 2 {
		t.Fatalf("冲突重读后应领到水位 1 之后的 2，实际 %d", n)
	}
	high, _ := store.Load("order", "e1")
	if high != 2 {
		t.Fatalf("最终水位应为 2，实际 %d", high)
	}
}

func TestFileSeqStoreSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seq", "highwater.jsonl")

	store1, err := OpenFileSeqStore(path)
	if err != nil {
		t.Fatal(err)
	}
	seq1, err := NewSequencer(store1)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := seq1.Next("order", "e1"); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := seq1.Next("order", "e2"); err != nil || n != 1 {
		t.Fatalf("新实体应从 1 开始，n=%d err=%v", n, err)
	}

	// 重新打开：水位必须延续，下一个号是 6，而不是重新从 1 编。
	store2, err := OpenFileSeqStore(path)
	if err != nil {
		t.Fatal(err)
	}
	seq2, err := NewSequencer(store2)
	if err != nil {
		t.Fatal(err)
	}
	n, err := seq2.Next("order", "e1")
	if err != nil {
		t.Fatal(err)
	}
	if n != 6 {
		t.Fatalf("重启后序号应延续到 6，实际 %d", n)
	}
}

func TestFileSeqStoreBootstrap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seq.jsonl")
	store, err := OpenFileSeqStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Bootstrap(map[string]int64{
		key("order", "old-1"): 99,
		key("order", "old-2"): 3,
	}); err != nil {
		t.Fatal(err)
	}
	// 回填只增不减。
	if err := store.Bootstrap(map[string]int64{key("order", "old-1"): 50}); err != nil {
		t.Fatal(err)
	}
	seq, _ := NewSequencer(store)
	if n, _ := seq.Next("order", "old-1"); n != 100 {
		t.Fatalf("回填后应从 100 继续，实际 %d", n)
	}
	if n, _ := seq.Next("order", "old-2"); n != 4 {
		t.Fatalf("回填后应从 4 继续，实际 %d", n)
	}

	// 重新打开仍生效。
	reopened, err := OpenFileSeqStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if high, _ := reopened.Load("order", "old-1"); high != 100 {
		t.Fatalf("重启后水位丢失：%d", high)
	}
}

func TestSequencerRejectsEmptyEntity(t *testing.T) {
	seq, _ := NewSequencer(NewMemSeqStore())
	if _, err := seq.Next("", "x"); err == nil {
		t.Fatal("空实体类型应拒绝")
	}
	if _, err := seq.Next("order", ""); err == nil {
		t.Fatal("空实体标识应拒绝")
	}
}

// 对照基准：临界区模拟真实水位存储（DB/落盘 CAS）的持锁延迟。
//
// 全局单调：所有实体共用一把锁，8 个 goroutine 即便写不同实体也完全串行。
// 实体内部单调：每实体一把锁，写不同实体的 goroutine 并行推进。
// 持锁延迟越接近真实 I/O，两者差距越大（8 实体时全局版吞吐约为分区版的 1/8）。
func benchmarkSequencer(b *testing.B, global bool) {
	const entities = 8
	store := newSlowStore(200 * time.Microsecond) // 模拟水位 CAS 的存储往返
	seq, _ := NewSequencer(store)
	g := &globalLockSeq{delay: 200 * time.Microsecond}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			if global {
				g.next()
			} else {
				_, _ = seq.Next("order", "e"+itoa(i%entities))
			}
			i++
		}
	})
}

// BenchmarkPerEntitySequencer 实体内部单调：不同实体并行发号。
func BenchmarkPerEntitySequencer(b *testing.B) { benchmarkSequencer(b, false) }

// BenchmarkGlobalSequencer 全局单调：一把锁串行全部发号。
func BenchmarkGlobalSequencer(b *testing.B) { benchmarkSequencer(b, true) }

// slowStore 在每次 CAS 上注入存储延迟，模拟数据库/文件水位往返。
type slowStore struct {
	*MemSeqStore
	delay time.Duration
}

func newSlowStore(delay time.Duration) *slowStore {
	return &slowStore{MemSeqStore: NewMemSeqStore(), delay: delay}
}

func (s *slowStore) CAS(et, eid string, want, next int64) error {
	time.Sleep(s.delay)
	return s.MemSeqStore.CAS(et, eid, want, next)
}

// globalLockSeq 是“全局单调序号”的等价实现：全实体共用一把锁。
type globalLockSeq struct {
	mu    sync.Mutex
	n     int64
	delay time.Duration
}

func (g *globalLockSeq) next() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	time.Sleep(g.delay) // 全局锁把存储延迟也串到了所有实体身上
	g.n++
	return g.n
}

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
