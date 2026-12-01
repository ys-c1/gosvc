// attacklab 复现“限流按租户计数、鉴权失败租户为空”导致的共享桶 DoS。
//
// 场景：攻击请求每秒两百条（上限），分四组强度 50/100/150/200 rps；
// 正常租户两个（acme、globex），各 5 rps，合计 10 rps。
// 同一流量分别打两种装配：
//   - 漏洞顺序：限流在外、鉴权在内（未鉴权请求带着空租户先过限流）
//   - 修复顺序：鉴权在外、限流在内（未鉴权请求 401，不接触限流）
package main

import (
	"fmt"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"gosvc/internal/model"
	"gosvc/internal/mw"
)

const (
	ratePerSec = 10 // 与 Options.RatePerSec 默认值一致
	duration   = 5 * time.Second
	legitEach  = 5 // 每个正常租户 5 rps，两个租户合计 10 rps
)

var intensities = []int{0, 50, 100, 150, 200} // 攻击 rps：0 为无攻击对照，其后四组强度

type counters struct {
	attack401 int64
	attack429 int64
	attack200 int64
	legit200  int64
	legit429  int64
	legit401  int64
}

// pace 以固定 rps 在 dur 内调用 fn，返回实际发出的请求数。
func pace(rps int, dur time.Duration, fn func(i int)) int {
	interval := time.Second / time.Duration(rps)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	deadline := time.NewTimer(dur)
	defer deadline.Stop()
	n := 0
	for {
		select {
		case <-deadline.C:
			return n
		case <-tick.C:
			fn(n)
			n++
		}
	}
}

func run(mode string, attackRPS int, l *mw.Limiter) (counters, []event) {
	tokens := map[string]string{"t-acme": "acme", "t-globex": "globex"}
	auth := mw.TenantAuth(tokens)
	terminal := model.Handler(func(c *model.Ctx) { c.Resp.Code = 200 })

	var chain model.Handler
	switch mode {
	case "vuln": // 限流在外（先），鉴权在内（后）：漏洞装配
		chain = mw.Chain(terminal, l.Middleware(), auth)
	case "fixed": // 鉴权在外（先），限流在内（后）：修复装配
		chain = mw.Chain(terminal, auth, l.Middleware())
	default:
		panic("unknown mode " + mode)
	}

	var cn counters
	var wg sync.WaitGroup
	var mu sync.Mutex
	var timeline []event
	start := time.Now()
	record := func(legit bool) {
		mu.Lock()
		timeline = append(timeline, event{time.Since(start).Seconds(), legit})
		mu.Unlock()
	}

	// 攻击者：全部使用伪造 token，鉴权必然失败。rps=0 时只跑正常流量做对照。
	if attackRPS > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pace(attackRPS, duration, func(i int) {
				c := model.NewCtx(&model.Req{
					Method: "POST", Path: "/orders/1/pay",
					Token: fmt.Sprintf("forged-%d", i), // 每条都不同，避免任何上游缓存
				})
				record(false)
				chain(c)
				switch c.Resp.Code {
				case 401:
					atomic.AddInt64(&cn.attack401, 1)
				case 429:
					atomic.AddInt64(&cn.attack429, 1)
				default:
					atomic.AddInt64(&cn.attack200, 1)
				}
			})
		}()
	}

	// 两个正常租户，各 5 rps，持合法 token。
	for _, tk := range []struct{ token, tenant string }{
		{"t-acme", "acme"}, {"t-globex", "globex"},
	} {
		tk := tk
		wg.Add(1)
		go func() {
			defer wg.Done()
			pace(legitEach, duration, func(i int) {
				c := model.NewCtx(&model.Req{
					Method: "POST", Path: "/orders/1/pay", Token: tk.token,
				})
				record(true)
				chain(c)
				switch c.Resp.Code {
				case 200:
					atomic.AddInt64(&cn.legit200, 1)
				case 429:
					atomic.AddInt64(&cn.legit429, 1)
				case 401:
					atomic.AddInt64(&cn.legit401, 1)
				}
			})
		}()
	}

	wg.Wait()
	sort.Slice(timeline, func(i, j int) bool { return timeline[i].t < timeline[j].t })
	return cn, timeline
}

// replay 把实测到达时间序列喂给与生产同规则的令牌桶，得到“给定真实到达模式”的理论失败率。
// 它与 simulate 的差别：simulate 假设均匀交错到达，replay 用压测里真实发生的到达时刻。
func replay(timeline []event) float64 {
	cap, rate := float64(ratePerSec), float64(ratePerSec)
	tokens, last := cap, 0.0
	legitTotal, legitFail := 0, 0
	for _, e := range timeline {
		tokens += (e.t - last) * rate
		if tokens > cap {
			tokens = cap
		}
		last = e.t
		if e.legit {
			legitTotal++
		}
		if tokens >= 1 {
			tokens--
		} else if e.legit {
			legitFail++
		}
	}
	return 100 * float64(legitFail) / float64(legitTotal)
}

// event 是仿真里的一次请求到达。
type event struct {
	t     float64
	legit bool
}

// simulate 用与生产代码完全相同的令牌桶规则做离散事件仿真：
// 初始满载 10，按 10/s 连续补充（封顶 10），到达先到先得、令牌不足即 429。
// 返回正常流量的理论失败率（百分比）。
func simulate(attackRPS, legitRPS int, windowSec float64) float64 {
	var evs []event
	for i := 0; float64(i)/float64(attackRPS) < windowSec; i++ {
		if attackRPS > 0 {
			evs = append(evs, event{float64(i) / float64(attackRPS), false})
		}
	}
	for i := 0; float64(i)/float64(legitRPS) < windowSec; i++ {
		evs = append(evs, event{float64(i) / float64(legitRPS), true})
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].t != evs[j].t {
			return evs[i].t < evs[j].t
		}
		return evs[i].legit // 同刻到达时让正常请求先取，给出对攻击者最不利的理论下界
	})

	cap, rate := float64(ratePerSec), float64(ratePerSec)
	tokens, last := cap, 0.0
	legitTotal, legitFail := 0, 0
	for _, e := range evs {
		tokens += (e.t - last) * rate
		if tokens > cap {
			tokens = cap
		}
		last = e.t
		if e.legit {
			legitTotal++
		}
		if tokens >= 1 {
			tokens--
		} else if e.legit {
			legitFail++
		}
	}
	return 100 * float64(legitFail) / float64(legitTotal)
}

// clump 统计实测时序里连续攻击请求的成团情况：返回最大连续攻击段长度与平均段长。
func clump(timeline []event) (maxRun, avgRun float64) {
	runs, cur, max := 0, 0, 0
	for _, e := range timeline {
		if !e.legit {
			cur++
			if cur > max {
				max = cur
			}
		} else if cur > 0 {
			runs++
			avgRun += float64(cur)
			cur = 0
		}
	}
	if cur > 0 {
		runs++
		avgRun += float64(cur)
	}
	if runs > 0 {
		avgRun /= float64(runs)
	}
	return float64(max), avgRun
}

func pct(num, den int64) float64 {
	if den == 0 {
		return 0
	}
	return 100 * float64(num) / float64(den)
}

func main() {
	fmt.Printf("rate/tenant=%d rps  正常租户=acme,globex 各 %d rps（合计 %d rps）  窗口=%v\n\n",
		ratePerSec, legitEach, legitEach*2, duration)

	for _, mode := range []string{"vuln", "fixed"} {
		label := map[string]string{"vuln": "漏洞顺序：限流→鉴权", "fixed": "修复顺序：鉴权→限流"}[mode]
		fmt.Printf("=== %s ===\n", label)
		fmt.Printf("%-8s | %-6s | %-26s | %-26s | %-10s | %s\n",
			"攻击rps", "桶数", "攻击 401/429/200", "正常 200/429/401", "正常失败率", "理论核对")

		for _, rps := range intensities {
			l := mw.NewLimiter(ratePerSec) // 每组全新桶表
			cn, timeline := run(mode, rps, l)
			buckets := l.Buckets()

			legitTotal := cn.legit200 + cn.legit429 + cn.legit401
			legitFail := cn.legit429 + cn.legit401
			measured := pct(legitFail, legitTotal)
			attackTotal := cn.attack401 + cn.attack429 + cn.attack200

			var devCol string
			if mode == "vuln" {
				uniform := simulate(rps, legitEach*2, duration.Seconds())
				replayed := replay(timeline)
				maxRun, avgRun := clump(timeline)
				devCol = fmt.Sprintf("偏差 %+.2fpp（实测时序理论 %.2f%%；均匀交错理论 %.2f%%；实到 %d；攻击段 最大%.0f/均%.1f 连）",
					measured-replayed, replayed, uniform, attackTotal+legitTotal, maxRun, avgRun)
			} else {
				devCol = fmt.Sprintf("—（攻击 401 不进限流，实到攻击 %d）", attackTotal)
			}

			fmt.Printf("%-8d | %-6d | %-4d/%-6d/%-13d | %-4d/%-6d/%-13d | %7.2f%% | %s 桶=%q\n",
				rps, len(buckets),
				cn.attack401, cn.attack429, cn.attack200,
				cn.legit200, cn.legit429, cn.legit401,
				measured, devCol, buckets)
		}
		fmt.Println()
	}
	os.Exit(0)
}
