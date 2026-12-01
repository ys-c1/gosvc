// 命令 limitlab 用进程内压测比较四种限流维度。
//
// 生产 mw.RateLimit 的令牌桶状态无法从外部观察，因此这里实现一个逐行等价的
// 带键限流器：同一套令牌补充/消耗逻辑，另加全局桶上限与桶数统计。
// 另用只构建一次的 mw.RateLimit 跑同一负载，校验两者放行数一致。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"gosvc/internal/model"
	"gosvc/internal/mw"
)

const (
	ratePerSec   = 10.0
	capacity     = 10.0
	clientRate   = 5.0
	bucketCap    = 1000
	warmup       = 2 * time.Second
	measurement  = 5 * time.Second
	tickEvery    = 200 * time.Millisecond // clientRate = 5/s
	smallClients = 20
	largeClients = 500
	smallTenant  = "acme"
	largeTenant  = "globex"
)

type scenario struct {
	Name   string // 报告用
	Dim    string // T | T+F | T+S
	FP     int    // 终端指纹取值空间，0 表示不使用指纹
	Issued bool   // 使用服务端签发的终端身份
}

var scenarios = []scenario{
	{Name: "T", Dim: "T"},
	{Name: "T+F200", Dim: "T+F", FP: 200},
	{Name: "T+F2000", Dim: "T+F", FP: 2000},
	{Name: "T+S", Dim: "T+S", Issued: true},
}

type client struct {
	tenant string
	idx    int
	key    string
	fp     int
}

// splitmix64 让指纹分配在取值空间内均匀且可复现。
func splitmix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func fingerprint(tenantIdx, idx, space int) int {
	return int(splitmix64(uint64(tenantIdx*100003+idx+7)) % uint64(space))
}

func buildClients(s scenario) []client {
	cs := make([]client, 0, smallClients+largeClients)
	add := func(tenant string, tenantIdx, n int) {
		for i := 0; i < n; i++ {
			c := client{tenant: tenant, idx: i}
			switch {
			case s.Dim == "T":
				c.key = tenant
			case s.Dim == "T+F":
				c.fp = fingerprint(tenantIdx, i, s.FP)
				c.key = fmt.Sprintf("%s|f:%d", tenant, c.fp)
			case s.Dim == "T+S":
				c.key = fmt.Sprintf("%s|s:%d", tenant, i)
			}
			cs = append(cs, c)
		}
	}
	add(smallTenant, 0, smallClients)
	add(largeTenant, 1, largeClients)
	return cs
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

type verdict int

const (
	vAllowed verdict = iota
	vThrottled
	vCapRejected
)

// limiter 与 mw.RateLimit 的桶算法等价，另加桶上限与计数。
type limiter struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	seen    map[string]struct{} // 仅统计：尝试过的不同键（不受上限限制）
	cap     int
	hits    atomic.Int64
}

func newLimiter(cap int) *limiter {
	return &limiter{buckets: map[string]*tokenBucket{}, seen: map[string]struct{}{}, cap: cap}
}

func (l *limiter) take(key string) verdict {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen[key] = struct{}{}
	b, ok := l.buckets[key]
	if !ok {
		if l.cap > 0 && len(l.buckets) >= l.cap {
			l.hits.Add(1)
			return vCapRejected
		}
		b = &tokenBucket{tokens: capacity, last: time.Now()}
		l.buckets[key] = b
	}
	now := time.Now()
	b.tokens += now.Sub(b.last).Seconds() * ratePerSec
	if b.tokens > capacity {
		b.tokens = capacity
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return vAllowed
	}
	return vThrottled
}

func (l *limiter) stats() (buckets, seen, capRejected int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets), len(l.seen), int(l.hits.Load())
}

type tenantStats struct {
	Name            string  `json:"tenant"`
	Clients         int     `json:"clients"`
	Requests        int64   `json:"requests"`
	Allowed         int64   `json:"allowed"`
	Throttled       int64   `json:"throttled"`
	CapRejected     int64   `json:"cap_rejected"`
	ReqSharePct     float64 `json:"req_share_pct"`
	AllowedSharePct float64 `json:"allowed_share_pct"`
	// 占比偏差 = 实际放行份额 − 请求份额，单位百分点。
	ShareDeviationPP float64 `json:"share_deviation_pp"`
	// 该租户内被挤请求占其请求的百分比。
	SqueezePct float64 `json:"squeeze_pct"`
}

type result struct {
	Scenario            string        `json:"scenario"`
	Dim                 string        `json:"dim"`
	FingerprintSpace    int           `json:"fingerprint_space"`
	Requests            int64         `json:"requests"`
	Allowed             int64         `json:"allowed"`
	Throttled           int64         `json:"throttled"`
	CapRejected         int64         `json:"cap_rejected"`
	Buckets             int           `json:"buckets"`
	DistinctKeys        int           `json:"distinct_keys_attempted"`
	MaxClientsPerBucket int           `json:"max_clients_per_bucket"`
	ExpectedSqueezePct  float64       `json:"expected_squeeze_pct"`
	AnalyticSqueezePct  float64       `json:"analytic_squeeze_pct"`
	MeasuredSqueezePct  float64       `json:"measured_squeeze_pct"`
	Tenants             []tenantStats `json:"tenants"`
	Note                string        `json:"note,omitempty"`
	DurationMS          int64         `json:"duration_ms"`
}

type counters struct {
	req, allowed, throttled, capped atomic.Int64
}

func (s *counters) add(v verdict) {
	s.req.Add(1)
	switch v {
	case vAllowed:
		s.allowed.Add(1)
	case vThrottled:
		s.throttled.Add(1)
	case vCapRejected:
		s.capped.Add(1)
	}
}

// occupancy 返回每个键上的客户端数，以及理论挤占率（忽略突发容量）。
func occupancy(cs []client) map[string]int {
	m := map[string]int{}
	for _, c := range cs {
		m[c.key]++
	}
	return m
}

func expectedSqueeze(cs []client, occ map[string]int) float64 {
	var squeezed float64
	for _, c := range cs {
		k := occ[c.key]
		share := 1.0
		if demand := clientRate * float64(k); demand > ratePerSec {
			share = ratePerSec / demand
		}
		squeezed += 1 - share
	}
	return 100 * squeezed / float64(len(cs))
}

// analyticSqueeze 只用可推导的量给出挤占率：k=1 时为 0；否则按
// 每键客户端数 k 与 λ/R 算长期份额，其中 T+F 的 k 由期望不同键数反推。
func analyticSqueeze(s scenario, cs []client) float64 {
	switch s.Dim {
	case "T":
		// 两个租户共用一个键：需求 (n1+n2)R，供给 λ。
		return 100 * math.Max(0, 1-ratePerSec/(clientRate*float64(len(cs))))
	case "T+S":
		return 0
	case "T+F":
		// 各租户客户端独立均匀取指纹，期望不同键数 B(m,n)=m(1-(1-1/m)^n)。
		var keys float64
		for _, cnt := range []int{smallClients, largeClients} {
			keys += float64(s.FP) * (1 - math.Pow(1-1/float64(s.FP), float64(cnt)))
		}
		k := float64(len(cs)) / keys
		return 100 * math.Max(0, 1-ratePerSec/(clientRate*k))
	}
	return 0
}

func run(s scenario, useProd bool) result {
	cs := buildClients(s)
	occ := occupancy(cs)
	maxK := 0
	for _, k := range occ {
		if k > maxK {
			maxK = k
		}
	}

	l := newLimiter(bucketCap)
	var prod model.Handler
	if useProd {
		// 只构建一次：桶表随中间件实例存活。
		prod = mw.RateLimit(int(ratePerSec))(func(*model.Ctx) {})
	}

	var small, large counters
	start := time.Now()
	t0 := start.Add(warmup)
	t1 := t0.Add(measurement)

	var wg sync.WaitGroup
	runClient := func(c client, ctr *counters) {
		defer wg.Done()
		r := rand.New(rand.NewSource(int64(splitmix64(uint64(c.idx) + uint64(len(c.tenant))*977))))
		// 相位错开，避免所有客户端同一毫秒打点形成人为惊群。
		time.Sleep(time.Duration(r.Int63n(int64(tickEvery))))
		tk := time.NewTicker(tickEvery)
		defer tk.Stop()
		for {
			now := <-tk.C
			if now.After(t1) {
				return
			}
			v := vAllowed
			if useProd {
				req := &model.Req{Tenant: c.key}
				ctx := model.NewCtx(req)
				prod(ctx)
				if ctx.Resp.Code == 429 {
					v = vThrottled
				}
			} else {
				v = l.take(c.key)
			}
			if !now.Before(t0) {
				ctr.add(v)
			}
		}
	}
	for _, c := range cs {
		wg.Add(1)
		if c.tenant == smallTenant {
			go runClient(c, &small)
		} else {
			go runClient(c, &large)
		}
	}
	wg.Wait()

	buckets, seen, _ := l.stats()
	if useProd {
		buckets, seen = -1, -1
	}
	totalReq := small.req.Load() + large.req.Load()
	allowed := small.allowed.Load() + large.allowed.Load()
	throttled := small.throttled.Load() + large.throttled.Load()
	capped := small.capped.Load() + large.capped.Load()

	res := result{
		Scenario: s.Name, Dim: s.Dim, FingerprintSpace: s.FP,
		Requests: totalReq, Allowed: allowed, Throttled: throttled, CapRejected: capped,
		Buckets: buckets, DistinctKeys: seen, MaxClientsPerBucket: maxK,
		ExpectedSqueezePct: expectedSqueeze(cs, occ),
		AnalyticSqueezePct: analyticSqueeze(s, cs),
		DurationMS:         time.Since(start).Milliseconds(),
	}
	if totalReq > 0 {
		res.MeasuredSqueezePct = 100 * float64(throttled+capped) / float64(totalReq)
	}
	for _, t := range []struct {
		name string
		n    int
		ctr  *counters
	}{{smallTenant, smallClients, &small}, {largeTenant, largeClients, &large}} {
		req := t.ctr.req.Load()
		al := t.ctr.allowed.Load()
		th := t.ctr.throttled.Load()
		cp := t.ctr.capped.Load()
		ts := tenantStats{Name: t.name, Clients: t.n, Requests: req, Allowed: al, Throttled: th, CapRejected: cp}
		if totalReq > 0 {
			ts.ReqSharePct = 100 * float64(req) / float64(totalReq)
			ts.AllowedSharePct = 100 * float64(al) / float64(allowed)
			ts.ShareDeviationPP = ts.AllowedSharePct - ts.ReqSharePct
		}
		if req > 0 {
			ts.SqueezePct = 100 * float64(th+cp) / float64(req)
		}
		res.Tenants = append(res.Tenants, ts)
	}
	if useProd {
		res.Note = "生产 mw.RateLimit（中间件只构建一次），桶表不可观察"
	}
	return res
}

// forgeProbe 模拟终端指纹可伪造：每租户一个攻击客户端，按请求轮换指纹。
// 展示桶数被上限截断，以及表满后新键被拒（与令牌不足的挤占分开计）。
func forgeProbe(perTenantRate int, space int) result {
	l := newLimiter(bucketCap)
	var small, large counters
	start := time.Now()
	t0 := start.Add(warmup)
	t1 := t0.Add(measurement)
	var wg sync.WaitGroup
	for ti, tenant := range []string{smallTenant, largeTenant} {
		wg.Add(1)
		go func(ti int, tenant string) {
			defer wg.Done()
			n := 0
			period := time.Second / time.Duration(perTenantRate)
			tk := time.NewTicker(period)
			defer tk.Stop()
			for now := range tk.C {
				if now.After(t1) {
					return
				}
				key := fmt.Sprintf("%s|f:%d", tenant, (n+ti)%space)
				n++
				v := l.take(key)
				if !now.Before(t0) {
					if tenant == smallTenant {
						small.add(v)
					} else {
						large.add(v)
					}
				}
			}
		}(ti, tenant)
	}
	// 正常客户端同时在线，复现“伪造流量与正常流量同表”的连带拒绝。
	cs := buildClients(scenario{Name: "T+F2000", Dim: "T+F", FP: space})
	var wg2 sync.WaitGroup
	for _, c := range cs {
		wg2.Add(1)
		go func(c client) {
			defer wg2.Done()
			r := rand.New(rand.NewSource(int64(splitmix64(uint64(c.idx) + uint64(len(c.tenant))*977))))
			time.Sleep(time.Duration(r.Int63n(int64(tickEvery))))
			tk := time.NewTicker(tickEvery)
			defer tk.Stop()
			for now := range tk.C {
				if now.After(t1) {
					return
				}
				v := l.take(c.key)
				if !now.Before(t0) {
					if c.tenant == smallTenant {
						small.add(v)
					} else {
						large.add(v)
					}
				}
			}
		}(c)
	}
	wg.Wait()
	wg2.Wait()
	buckets, seen, _ := l.stats()
	req := small.req.Load() + large.req.Load()
	al := small.allowed.Load() + large.allowed.Load()
	th := small.throttled.Load() + large.throttled.Load()
	cp := small.capped.Load() + large.capped.Load()
	res := result{
		Scenario: "T+F2000 + 伪造轮换", Dim: "T+F", FingerprintSpace: space,
		Requests: req, Allowed: al, Throttled: th, CapRejected: cp,
		Buckets: buckets, DistinctKeys: seen,
		Note:       "每租户一个攻击客户端按请求轮换指纹；正常指纹取值空间 " + fmt.Sprint(space),
		DurationMS: time.Since(start).Milliseconds(),
	}
	for _, t := range []struct {
		name string
		n    int
		ctr  *counters
	}{{smallTenant, smallClients, &small}, {largeTenant, largeClients, &large}} {
		ts := tenantStats{Name: t.name, Clients: t.n, Requests: t.ctr.req.Load(), Allowed: t.ctr.allowed.Load(),
			Throttled: t.ctr.throttled.Load(), CapRejected: t.ctr.capped.Load()}
		if req > 0 {
			ts.ReqSharePct = 100 * float64(ts.Requests) / float64(req)
			ts.AllowedSharePct = 100 * float64(ts.Allowed) / float64(al)
			ts.ShareDeviationPP = ts.AllowedSharePct - ts.ReqSharePct
		}
		if ts.Requests > 0 {
			ts.SqueezePct = 100 * float64(ts.Throttled+ts.CapRejected) / float64(ts.Requests)
		}
		res.Tenants = append(res.Tenants, ts)
	}

	return res
}

func main() {
	short := flag.Bool("short", false, "只跑一遍 T 做冒烟")
	forgeRate := flag.Int("forge-rate", 600, "伪造客户端每租户每秒请求数")
	outPath := flag.String("out", "exp/limitlab/results.json", "结果输出路径")
	flag.Parse()

	if *short {
		r := run(scenarios[0], true)
		b, _ := json.MarshalIndent(r, "", "  ")
		fmt.Println(string(b))
		return
	}

	var all []result
	// 先跑生产中间件（只构建一次），作为等价性校验。
	prodT := run(scenarios[0], true)
	fmt.Fprintf(os.Stderr, "prod  T: req=%d allowed=%d throttled=%d\n",
		prodT.Requests, prodT.Allowed, prodT.Throttled)

	for _, s := range scenarios {
		r := run(s, false)
		all = append(all, r)
		fmt.Fprintf(os.Stderr, "%-10s req=%d allowed=%d squeezed=%d capRej=%d buckets=%d seen=%d maxK=%d 理论挤占=%.2f%%\n",
			r.Scenario, r.Requests, r.Allowed, r.Throttled, r.CapRejected,
			r.Buckets, r.DistinctKeys, r.MaxClientsPerBucket, r.ExpectedSqueezePct)
		for _, t := range r.Tenants {
			fmt.Fprintf(os.Stderr, "  %-7s req=%d allowed=%d squeezed=%d capRej=%d squeeze=%.2f%% share dev=%.2fpp\n",
				t.Name, t.Requests, t.Allowed, t.Throttled, t.CapRejected, t.SqueezePct, t.ShareDeviationPP)
		}
	}

	probe := forgeProbe(*forgeRate, 2000)
	all = append(all, probe)
	fmt.Fprintf(os.Stderr, "forge probe req=%d allowed=%d squeezed=%d capRej=%d buckets=%d seen=%d\n",
		probe.Requests, probe.Allowed, probe.Throttled, probe.CapRejected, probe.Buckets, probe.DistinctKeys)

	if err := writeJSON(*outPath, all, prodT); err != nil {
		fmt.Fprintln(os.Stderr, "write:", err)
		os.Exit(1)
	}
	printTable(all, prodT)
}

type archive struct {
	GeneratedAt string   `json:"generated_at"`
	Config      any      `json:"config"`
	ProdT       result   `json:"prod_t_check"`
	Results     []result `json:"results"`
}

func writeJSON(path string, rs []result, prodT result) error {
	a := archive{
		GeneratedAt: time.Now().Format(time.RFC3339),
		Config: map[string]any{
			"tenants":             []string{smallTenant, largeTenant},
			"clients":             map[string]int{smallTenant: smallClients, largeTenant: largeClients},
			"client_rate_per_sec": clientRate,
			"bucket_rate_per_sec": ratePerSec,
			"bucket_cap":          bucketCap,
			"warmup_sec":          warmup.Seconds(),
			"measure_sec":         measurement.Seconds(),
		},
		ProdT: prodT, Results: rs,
	}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func printTable(rs []result, prodT result) {
	fmt.Printf("\n四组维度（租户 %s:%d + %s:%d，客户端 %g req/s，桶 %g/s，上限 %d）\n",
		smallTenant, smallClients, largeTenant, largeClients, clientRate, ratePerSec, bucketCap)
	fmt.Printf("%-12s %6s %8s %8s %7s %7s %8s %8s %10s %10s\n",
		"维度", "请求", "放行", "挤占", "桶满拒", "桶数", "maxK", "理论挤%", "实测挤%", "大租户偏差pp")
	for _, r := range rs {
		var dev float64
		large := r.Tenants[1]
		dev = large.ShareDeviationPP
		fmt.Printf("%-12s %6d %8d %8d %7d %7d %8d %8.2f %10.2f %10.2f\n",
			r.Scenario, r.Requests, r.Allowed, r.Throttled, r.CapRejected, r.Buckets,
			r.MaxClientsPerBucket, r.ExpectedSqueezePct, r.MeasuredSqueezePct, dev)
	}
	fmt.Printf("\n生产中间件（T，构建一次）与克隆器校验：prod allowed=%d vs clone=%d（差 %d）\n",
		prodT.Allowed, rs[0].Allowed, prodT.Allowed-rs[0].Allowed)
}
