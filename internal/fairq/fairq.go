// Package fairq 是多客户共享队列的公平调度参考模型。
//
// 它与 artifacts/fair-queue/fairq.py 的确定性模型一一对应：
// 单服务线程、固定服务时长、t=0 突发入队、非抢占、工作守恒，
// 相邻不同客户的服务之间计入切换开销。包内测试把报告中的关键数字
// （5 vs 50 微算例、D=1000 的 G3=5:50 比例组、FIFO 线性挤压、
// RR 约 10 倍改善与 ~0.9% 吞吐代价、总等待顺序不变）固化为可执行断言。
package fairq

import (
	"sort"
	"time"
)

const (
	// DefaultService 单请求服务时间 10ms（μ = 100 req/s），
	// D=1000 的满队排空时间恰为 10s，对应事故中“平均等十秒”的量级。
	DefaultService = 10 * time.Millisecond
	// DefaultSwitchCost 每次客户切换的记账/调度/局部性开销基准 0.5ms。
	DefaultSwitchCost = 500 * time.Microsecond
	// DefaultDeadline 主超时/SLA 阈值 5s。
	DefaultDeadline = 5 * time.Second
	// Depth 队列深度参数（题定一千）。
	Depth = 1000

	CustomerS = "S" // 示例小客户（其余客户/在线交互侧代表）
	CustomerL = "L" // 示例大客户（批量任务侧）

	ClassInteractive = "interactive"
	ClassBatch        = "batch"

	ResourceOnline = "online"
	ResourceBatch  = "batch"
)

// Job 是队列中的一个请求。Arrival 固定为 0（突发批次在 t=0 全部入队）。
type Job struct {
	ID       int
	Tenant   string
	Class    string
	Resource string
	Service  time.Duration
}

// Record 是单个请求的时间线记录（相对 t=0 的时长）。
type Record struct {
	JobID  int
	Tenant string
	Start  time.Duration // 开始服务时刻（排队等待结束）
	Wait   time.Duration // 排队等待 = Start - Arrival(0)
	End    time.Duration
	Switch time.Duration // 服务前发生的客户切换开销
}

// BuildPair 构造题定字面微算例：大客户 nL 个批量请求先入队，
// 小客户 nS 个请求后入队（事故形态：批量先占满队列）。
func BuildPair(nS, nL int) []Job {
	jobs := make([]Job, 0, nS+nL)
	id := 0
	for i := 0; i < nL; i++ {
		jobs = append(jobs, Job{ID: id, Tenant: CustomerL, Class: ClassBatch,
			Resource: ResourceBatch, Service: DefaultService})
		id++
	}
	for i := 0; i < nS; i++ {
		jobs = append(jobs, Job{ID: id, Tenant: CustomerS, Class: ClassInteractive,
			Resource: ResourceOnline, Service: DefaultService})
		id++
	}
	return jobs
}

// BuildScaled 把比例权重 (wS:wL) 按队列深度 n 等比放大，顺序同为 L 块在前、S 块在后。
// 小客户计数取 ceil(n*wS/(wS+wL))，与 Python 实验产物中的计数一致
// （G1 5:5→500/500；G2 5:15→250/750；G3 5:50→91/909；G4 5:100→48/952）。
func BuildScaled(wS, wL, n int) []Job {
	nS := (n*wS + wS + wL - 1) / (wS + wL) // ceil(n*wS/total)
	return BuildPair(nS, n-nS)
}

// OrderFIFO 返回全局先进先出服务顺序（即 jobs 的入队顺序）。
func OrderFIFO(jobs []Job) []int {
	order := make([]int, len(jobs))
	for i := range jobs {
		order[i] = i
	}
	return order
}

// queueBuckets 按 key 分组并记录 key 首次出现的顺序（入队序）。
func queueBuckets(jobs []Job, key func(Job) string) (map[string][]int, []string) {
	queues := map[string][]int{}
	order := []string{}
	for i, j := range jobs {
		k := key(j)
		if _, ok := queues[k]; !ok {
			order = append(order, k)
		}
		queues[k] = append(queues[k], i)
	}
	return queues, order
}

// OrderTenantRR 按客户严格轮转：每轮按客户首次出现顺序，
// 从每个非空客户队首取 1 个请求。
func OrderTenantRR(jobs []Job) []int {
	queues, custOrder := queueBuckets(jobs, func(j Job) string { return j.Tenant })
	ptr := make(map[string]int, len(custOrder))
	seq := []int{}
	for {
		progressed := false
		for _, c := range custOrder {
			q := queues[c]
			if ptr[c] < len(q) {
				seq = append(seq, q[ptr[c]])
				ptr[c]++
				progressed = true
			}
		}
		if !progressed {
			return seq
		}
	}
}

// OrderClassPriority 按业务类别隔离：interactive 严格优先于 batch，同类内 FIFO。
func OrderClassPriority(jobs []Job) []int {
	prio := map[string]int{ClassInteractive: 0, ClassBatch: 1}
	seq := make([]int, len(jobs))
	for i := range jobs {
		seq[i] = i
	}
	sort.SliceStable(seq, func(a, b int) bool {
		pa, pb := prio[jobs[seq[a]].Class], prio[jobs[seq[b]].Class]
		if pa != pb {
			return pa < pb
		}
		return seq[a] < seq[b]
	})
	return seq
}

// OrderResourceWRR 按接口/资源池加权轮转：online 与 batch 两个资源队列
// 每次访问分别连续服务 wOnline / wBatch 个请求（基准 3:7，在线保留 30% 份额）。
func OrderResourceWRR(jobs []Job, wOnline, wBatch int) []int {
	queues, _ := queueBuckets(jobs, func(j Job) string { return j.Resource })
	resOrder := []string{ResourceOnline, ResourceBatch}
	weights := map[string]int{ResourceOnline: wOnline, ResourceBatch: wBatch}
	ptr := map[string]int{}
	seq := []int{}
	for {
		progressed := false
		for _, k := range resOrder {
			q := queues[k]
			w := weights[k]
			served := 0
			for served < w && ptr[k] < len(q) {
				seq = append(seq, q[ptr[k]])
				ptr[k]++
				served++
				progressed = true
			}
		}
		if !progressed {
			return seq
		}
	}
}

// OrderDRRQuota 按客户配额的赤字轮转：每轮每客户累加 quantum 个请求的赤字，
// 按请求粒度 1 扣减；队列清空时赤字清零。quantum=10 表示每客户每轮最多 10 槽。
func OrderDRRQuota(jobs []Job, quantum int) []int {
	queues, custOrder := queueBuckets(jobs, func(j Job) string { return j.Tenant })
	ptr := map[string]int{}
	deficit := map[string]float64{}
	seq := []int{}
	for {
		progressed := false
		for _, c := range custOrder {
			q := queues[c]
			deficit[c] += float64(quantum)
			for ptr[c] < len(q) && deficit[c] >= 1 {
				seq = append(seq, q[ptr[c]])
				ptr[c]++
				deficit[c] -= 1
				progressed = true
			}
			if ptr[c] >= len(q) {
				deficit[c] = 0
			}
		}
		if !progressed {
			return seq
		}
	}
}

// Simulate 按给定服务顺序推进时间线；相邻请求客户不同时先计入 switchCost。
// 所有请求到达时刻为 0，故 Record.Wait 即开始时刻。
func Simulate(jobs []Job, order []int, switchCost time.Duration) []Record {
	t := time.Duration(0)
	prevTenant := ""
	recs := make([]Record, 0, len(order))
	for _, idx := range order {
		j := jobs[idx]
		var sw time.Duration
		if prevTenant != "" && j.Tenant != prevTenant {
			sw = switchCost
		}
		t += sw
		start := t
		recs = append(recs, Record{
			JobID: j.ID, Tenant: j.Tenant,
			Start: start, Wait: start, End: start + j.Service, Switch: sw,
		})
		t = start + j.Service
		prevTenant = j.Tenant
	}
	return recs
}

// Makespan 返回最后一个请求的完成时刻（总排空时间）。
func Makespan(recs []Record) time.Duration {
	return recs[len(recs)-1].End
}

// Stats 是单个客户的等待统计。
type Stats struct {
	N          int
	Mean       time.Duration
	P95        time.Duration
	Max        time.Duration
	WaitSum    time.Duration
	TimeoutN   int
	ExcessMean time.Duration // 超时请求超出 deadline 的平均时长
	ExcessMax  time.Duration // 最大超出
}

// TenantStats 汇总指定客户的等待分布与超时偏差（wait > deadline 计超时）。
func TenantStats(recs []Record, tenant string, deadline time.Duration) Stats {
	var waits []time.Duration
	var sum time.Duration
	var excessSum time.Duration
	var excessMax time.Duration
	timeoutN := 0
	for _, r := range recs {
		if r.Tenant != tenant {
			continue
		}
		waits = append(waits, r.Wait)
		sum += r.Wait
		if r.Wait > deadline {
			timeoutN++
			ex := r.Wait - deadline
			excessSum += ex
			if ex > excessMax {
				excessMax = ex
			}
		}
	}
	sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
	st := Stats{N: len(waits), WaitSum: sum, Max: waits[len(waits)-1], TimeoutN: timeoutN,
		ExcessMax: excessMax}
	st.Mean = sum / time.Duration(len(waits))
	if timeoutN > 0 {
		st.ExcessMean = excessSum / time.Duration(timeoutN)
	}
	// 线性插值 p95（与 Python 实验的 quantile 口径一致）
	if len(waits) == 1 {
		st.P95 = waits[0]
	} else {
		pos := 0.95 * float64(len(waits)-1)
		lo := int(pos)
		hi := lo + 1
		if hi > len(waits)-1 {
			hi = len(waits) - 1
		}
		frac := pos - float64(lo)
		st.P95 = time.Duration(float64(waits[lo])*(1-frac) + float64(waits[hi])*frac)
	}
	return st
}

// ThroughputLossPct 返回方案吞吐相对基准吞吐的下降百分比。
func ThroughputLossPct(makespan, baseMakespan time.Duration, n int) float64 {
	thr := float64(n) / makespan.Seconds()
	base := float64(n) / baseMakespan.Seconds()
	return (base - thr) / base * 100
}
