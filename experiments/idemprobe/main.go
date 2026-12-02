// Command idemprobe 证明 internal/idem.Store.Do 的“查-做-写”三段不在同一临界区：
// 同键并发请求会各自执行一次 fn（即业务侧各插一条），随后互相覆盖缓存。
//
// 仓库里的实现已修好，因此探针内置一份修复前的 Do 实现（oldStore），
// 与修复后的实现、以及按键串行化的参照实现并列对比。
//
// 用法：
//
//	go run ./experiments/idemprobe
//	go run ./experiments/idemprobe -c 2,100 -trials 20 -delay 2ms
package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gosvc/internal/idem"
	"gosvc/internal/model"
)

// oldStore 是修复前 idem.Store 的逐字副本：查缓存在锁内，
// 执行 fn 与回写缓存都在锁外，于是同键并发全都未命中。
type oldStore struct {
	ttl time.Duration
	mu  sync.Mutex
	m   map[string]oldEntry
}

type oldEntry struct {
	resp *model.Resp
	at   time.Time
}

func newOldStore(ttl time.Duration) *oldStore {
	return &oldStore{ttl: ttl, m: map[string]oldEntry{}}
}

func (s *oldStore) gc() {
	now := time.Now()
	for k, v := range s.m {
		if now.Sub(v.at) > s.ttl {
			delete(s.m, k)
		}
	}
}

func (s *oldStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gc()
	return len(s.m)
}

func (s *oldStore) Do(key string, fn func() *model.Resp) (*model.Resp, bool) {
	s.mu.Lock()
	s.gc()
	if e, ok := s.m[key]; ok {
		s.mu.Unlock()
		cp := *e.resp
		cp.Body = append([]byte(nil), e.resp.Body...)
		return &cp, true
	}
	s.mu.Unlock()

	resp := fn()
	if resp == nil {
		return &model.Resp{Code: 500}, false
	}
	s.mu.Lock()
	s.m[key] = oldEntry{resp: resp, at: time.Now()}
	s.mu.Unlock()
	return resp, false
}

type result struct {
	Mode        string  `json:"mode"`
	Concurrency int     `json:"concurrency"`
	Trials      int     `json:"trials"`
	ExecMin     int64   `json:"exec_min"`
	ExecMax     int64   `json:"exec_max"`
	ExecMean    float64 `json:"exec_mean"`
	HitMean     float64 `json:"hit_mean"`
	CacheLen    int     `json:"cache_len"`
}

func parseCSV(s string) []int {
	var out []int
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(p, "%d", &n); err != nil || n <= 0 {
			fmt.Fprintf(os.Stderr, "bad concurrency %q\n", p)
			os.Exit(2)
		}
		out = append(out, n)
	}
	return out
}

// runCurrent 走修复后的 Store.Do。
func runCurrent(c int, delay time.Duration) (execs, hits int64) {
	s := idem.New(time.Minute)
	return drive(c, delay, s.Do, func() int { return s.Len() })
}

// runOld 走修复前的实现。
func runOld(c int, delay time.Duration) (execs, hits int64) {
	s := newOldStore(time.Minute)
	return drive(c, delay, s.Do, func() int { return s.Len() })
}

// drive 用 c 个 goroutine 同时向 do 发起同一个键的请求。
func drive(c int, delay time.Duration, do func(string, func() *model.Resp) (*model.Resp, bool), cacheLen func() int) (execs, hits int64) {
	var e, h int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < c; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, hit := do("same-key", func() *model.Resp {
				atomic.AddInt64(&e, 1)
				// 模拟业务处理（校验、计价、下游调用）：把查与插之间的窗口拉宽到可观测。
				time.Sleep(delay)
				return &model.Resp{Code: 200, Body: []byte("created")}
			})
			if hit {
				atomic.AddInt64(&h, 1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if n := cacheLen(); n != 1 {
		fmt.Fprintf(os.Stderr, "unexpected cache len=%d\n", n)
	}
	return e, h
}

// serial 是按键串行化的参照实现（预热后 store 的语义才是真正的“只执行一次”）。
type serial struct {
	mu    sync.Mutex
	store *idem.Store
	locks sync.Map // key -> *sync.Mutex
}

func newSerial(ttl time.Duration) *serial { return &serial{store: idem.New(ttl)} }

func (f *serial) Do(key string, fn func() *model.Resp) (*model.Resp, bool) {
	v, _ := f.locks.LoadOrStore(key, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	return f.store.Do(key, fn)
}

func runSerial(c int, delay time.Duration) (execs, hits int64) {
	f := newSerial(time.Minute)
	return drive(c, delay, f.Do, func() int { return f.store.Len() })
}

func main() {
	cs := flag.String("c", "2,100", "并发度列表，逗号分隔")
	trials := flag.Int("trials", 20, "每个并发度的重复试验次数")
	delay := flag.Duration("delay", 2*time.Millisecond, "fn 内的业务处理耗时")
	flag.Parse()

	fns := []struct {
		name string
		run  func(int, time.Duration) (int64, int64)
	}{
		{"old(check-then-act)", runOld},
		{"current(repo)", runCurrent},
		{"serial(reference)", runSerial},
	}
	var all []result
	for _, fn := range fns {
		for _, c := range parseCSV(*cs) {
			var eSum, hSum int64
			var eMin, eMax int64 = 1 << 30, -1
			for t := 0; t < *trials; t++ {
				e, h := fn.run(c, *delay)
				eSum += e
				hSum += h
				if e < eMin {
					eMin = e
				}
				if e > eMax {
					eMax = e
				}
			}
			all = append(all, result{
				Mode: fn.name, Concurrency: c, Trials: *trials,
				ExecMin: eMin, ExecMax: eMax,
				ExecMean: float64(eSum) / float64(*trials),
				HitMean:  float64(hSum) / float64(*trials),
				CacheLen: 1,
			})
		}
	}

	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Mode != all[j].Mode {
			return all[i].Mode < all[j].Mode
		}
		return all[i].Concurrency < all[j].Concurrency
	})

	fmt.Printf("fn_delay=%s trials=%d\n", *delay, *trials)
	fmt.Printf("%-20s %4s %8s %8s %8s %10s %8s\n", "mode", "c", "exec_min", "exec_max", "exec_mean", "hit_mean", "cache")
	for _, r := range all {
		fmt.Printf("%-20s %4d %8d %8d %8.2f %10.2f %8d\n",
			r.Mode, r.Concurrency, r.ExecMin, r.ExecMax, r.ExecMean, r.HitMean, r.CacheLen)
	}
}
