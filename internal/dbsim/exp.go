package dbsim

import (
	"context"
	"math/rand"
	"sort"
	"sync"
	"time"
)

// Params 是一次实验的全部参数。
type Params struct {
	PoolSize      int           // 主库/只读库各自的连接数
	ReportConc    int           // 报表并发（常驻报表 worker 数）
	ReportHold    time.Duration // 报表单次占用连接时长
	WriteHold     time.Duration // 下单事务占用连接时长
	Lag           time.Duration // 主备复制延迟
	WriteDeadline time.Duration // 下单客户端排队超时
	WriteShare    float64       // 写请求占全部请求的比例（0.3 = 三成）
	Duration      time.Duration // 实验时长
	Window        time.Duration // 量测窗口：去掉首尾各 Window
	Bucket        time.Duration // 监控曲线分桶
	Split         bool          // 是否读写分离
	Seed          int64
}

// BucketStats 是一个监控分桶。
type BucketStats struct {
	T              time.Duration // 桶中点（相对实验开始）
	WriteWaitAvg   time.Duration
	WritesDone     int
	WritesTimedOut int
	PrimaryInUse   float64
	ReplicaInUse   float64
	ReplicaLag     time.Duration
}

// Result 是一次实验的汇总。
type Result struct {
	P                Params
	Rules            []Rule
	WritesAttempted  int
	WritesCompleted  int
	WritesTimedOut   int
	ReportsCompleted int
	WriteWaitAvg     time.Duration
	WriteWaitP95     time.Duration
	StalenessAvg     time.Duration // 报表读到的数据延迟（落后主库）
	WriteShareActual float64       // 实际完成的写请求占比
	Series           []BucketStats
	RuleHits         map[QueryType]int
}

type wrec struct {
	at   time.Duration
	wait time.Duration
}

// Run 执行一次实验并汇总。报表按固定并发常驻，写请求按泊松流到达，
// 速率由报表速率与 WriteShare 推出，保证写占三成。
func Run(p Params) *Result {
	primary := NewPool(Primary, p.PoolSize)
	replica := NewPool(Replica, p.PoolSize)
	store := NewVersionStore(p.Lag)
	rules := Rules(p.Split)
	r := &Result{P: p, Rules: rules, RuleHits: map[QueryType]int{}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	nB := int(p.Duration / p.Bucket)

	var mu sync.Mutex
	hits := map[QueryType]int{}
	var completed []wrec
	var timeouts []time.Duration
	var attempted, reportsDone int
	var staleSum time.Duration
	var staleN int

	bWait := make([]time.Duration, nB)
	bDone := make([]int, nB)
	bTO := make([]int, nB)
	bPrim := make([]float64, nB)
	bRep := make([]float64, nB)
	bLag := make([]time.Duration, nB)
	bN := make([]int, nB)

	inWindow := func(at time.Duration) bool {
		return at >= p.Window && at < p.Duration-p.Window
	}
	bucketOf := func(at time.Duration) int {
		b := int(at / p.Bucket)
		if b < 0 {
			return 0
		}
		if b >= nB {
			return nB - 1
		}
		return b
	}

	var wg sync.WaitGroup

	// 报表 worker：固定并发，循环 取连接→执行→归还。
	for i := 0; i < p.ReportConc; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pool := primary
			if Route(rules, QTReport) == Replica {
				pool = replica
			}
			for ctx.Err() == nil {
				if _, ok := pool.Acquire(ctx, 30*time.Second); !ok {
					return
				}
				time.Sleep(p.ReportHold)
				v := store.Latest()
				if pool == replica {
					v = store.Visible()
				}
				st := store.LagBehind(v)
				pool.Release()
				at := time.Since(start)
				mu.Lock()
				hits[QTReport]++
				if inWindow(at) {
					reportsDone++
					staleSum += st
					staleN++
				}
				mu.Unlock()
			}
		}()
	}

	// 写请求泊松流：下单 = 事务内读 + 写，同一条主库连接。
	reportRate := float64(p.ReportConc) / p.ReportHold.Seconds()
	writeRate := reportRate * p.WriteShare / (1 - p.WriteShare)
	rng := rand.New(rand.NewSource(p.Seed))
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			dt := time.Duration(rng.ExpFloat64() / writeRate * float64(time.Second))
			select {
			case <-ctx.Done():
				return
			case <-time.After(dt):
			}
			at := time.Since(start)
			if at >= p.Duration {
				return
			}
			mu.Lock()
			if inWindow(at) {
				attempted++
			}
			mu.Unlock()
			wg.Add(1)
			go func(at time.Duration) {
				defer wg.Done()
				wait, ok := primary.Acquire(ctx, p.WriteDeadline)
				if !ok {
					if ctx.Err() == nil {
						mu.Lock()
						timeouts = append(timeouts, at)
						bTO[bucketOf(at)]++
						mu.Unlock()
					}
					return
				}
				time.Sleep(p.WriteHold)
				store.Commit(time.Now())
				primary.Release()
				mu.Lock()
				hits[QTWrite]++
				hits[QTTxRead]++
				completed = append(completed, wrec{at: at, wait: wait})
				b := bucketOf(at)
				bWait[b] += wait
				bDone[b]++
				mu.Unlock()
			}(at)
		}
	}()

	// 监控采样：连接占用与副本延迟。
	var monWg sync.WaitGroup
	monWg.Add(1)
	go func() {
		defer monWg.Done()
		tk := time.NewTicker(10 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case t := <-tk.C:
				el := t.Sub(start)
				if el >= p.Duration {
					continue
				}
				b := bucketOf(el)
				mu.Lock()
				bPrim[b] += float64(primary.InUse())
				bRep[b] += float64(replica.InUse())
				bLag[b] += store.LagBehind(store.Visible())
				bN[b]++
				mu.Unlock()
			}
		}
	}()

	time.Sleep(p.Duration)
	cancel()
	wg.Wait()
	monWg.Wait()

	// 汇总量测窗口。
	var waits []time.Duration
	timedOut := 0
	for _, w := range completed {
		if inWindow(w.at) {
			waits = append(waits, w.wait)
		}
	}
	for _, at := range timeouts {
		if inWindow(at) {
			timedOut++
		}
	}
	r.WritesAttempted = attempted
	r.WritesCompleted = len(waits)
	r.WritesTimedOut = timedOut
	r.ReportsCompleted = reportsDone
	r.RuleHits = hits
	if len(waits) > 0 {
		var sum time.Duration
		for _, w := range waits {
			sum += w
		}
		r.WriteWaitAvg = sum / time.Duration(len(waits))
		sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
		r.WriteWaitP95 = waits[len(waits)*95/100]
	}
	if staleN > 0 {
		r.StalenessAvg = staleSum / time.Duration(staleN)
	}
	if done := r.WritesCompleted + r.ReportsCompleted; done > 0 {
		r.WriteShareActual = float64(r.WritesCompleted) / float64(done)
	}
	for b := 0; b < nB; b++ {
		bs := BucketStats{
			T:              time.Duration(b)*p.Bucket + p.Bucket/2,
			WritesDone:     bDone[b],
			WritesTimedOut: bTO[b],
		}
		if bDone[b] > 0 {
			bs.WriteWaitAvg = bWait[b] / time.Duration(bDone[b])
		}
		if bN[b] > 0 {
			bs.PrimaryInUse = bPrim[b] / float64(bN[b])
			bs.ReplicaInUse = bRep[b] / float64(bN[b])
			bs.ReplicaLag = bLag[b] / time.Duration(bN[b])
		}
		r.Series = append(r.Series, bs)
	}
	return r
}
