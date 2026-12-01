// Package poolq 复现"池满之后"的排队行为:用离散事件仿真对比两种
// 超时计时起点(入队起算 / 出队起算)下的等待分布与超时请求占比。
//
// 计时起点按"规则集合"建模:等待队列被划分为若干段,每段配且只配
// 一条起点规则,因此规则条数恒等于段数。请求入队时按所在段确定计时
// 起点,起点一旦确定不再变更,保证截止时刻单调、不会越排越晚。
package poolq

import (
	"container/heap"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"time"
)

// Start 是超时计时起点。
type Start int

const (
	// StartEnqueue 入队起算:截止时刻 = 到达时刻 + Timeout,覆盖整个
	// 排队等待。等满 Timeout 仍未获得 worker 即被拒,拒绝时刻恒等于
	// 到达 + Timeout,因此等待分布在 Timeout 处被截断。
	StartEnqueue Start = iota
	// StartDequeue 出队起算:排队阶段不计时,获得 worker 后才开始计
	// 执行超时。排队等待无上限,会一直等到池空,分布呈长尾。
	StartDequeue
)

func (s Start) String() string {
	if s == StartEnqueue {
		return "enqueue"
	}
	return "dequeue"
}

// Segment 是等待队列的一段:[Lo,Hi) 为距队首的位置区间,末段 Hi<0
// 表示一直延伸到队尾。
type Segment struct{ Lo, Hi int }

// RuleSet 把等待队列划分为若干段,每段配一条计时起点规则。
// 不变式:规则条数 == 段数。多一条则段间冲突,少一条则该段行为未定义。
type RuleSet struct {
	segs   []Segment
	starts []Start
}

// NewRuleSet 校验段划分从队首 0 开始、不重不漏地覆盖到队尾,
// 且起点规则条数等于段数。
func NewRuleSet(segs []Segment, starts []Start) (*RuleSet, error) {
	if len(segs) == 0 {
		return nil, errors.New("poolq: 等待队列至少划分一段")
	}
	if len(starts) != len(segs) {
		return nil, fmt.Errorf("poolq: 计时起点规则 %d 条,段 %d 个:规则条数必须等于段数",
			len(starts), len(segs))
	}
	want := 0
	for i, s := range segs {
		if s.Lo != want {
			return nil, fmt.Errorf("poolq: 第 %d 段从位置 %d 开始,期望 %d:段间不得有重叠或空洞",
				i, s.Lo, want)
		}
		if i+1 < len(segs) {
			if s.Hi <= s.Lo {
				return nil, fmt.Errorf("poolq: 第 %d 段 [%d,%d) 为空或反向", i, s.Lo, s.Hi)
			}
			want = s.Hi
		} else if s.Hi >= 0 {
			return nil, fmt.Errorf("poolq: 末段 [%d,%d) 未延伸到队尾,末段 Hi 必须 <0", s.Lo, s.Hi)
		}
	}
	return &RuleSet{
		segs:   append([]Segment(nil), segs...),
		starts: append([]Start(nil), starts...),
	}, nil
}

// Segments 返回段数;规则条数恒等于它。
func (r *RuleSet) Segments() int { return len(r.segs) }

// startAt 返回位置 pos(距队首)所在段的计时起点。
func (r *RuleSet) startAt(pos int) Start {
	for i, s := range r.segs {
		if pos >= s.Lo && (s.Hi < 0 || pos < s.Hi) {
			return r.starts[i]
		}
	}
	return r.starts[len(r.starts)-1]
}

// Config 是一次仿真的参数。
type Config struct {
	Workers  int           // 池大小(worker 数)
	Timeout  time.Duration // 超时预算 T
	Rate     float64       // 到达率,req/s(泊松到达)
	Service  time.Duration // 平均服务时长(指数分布)
	Duration time.Duration // 仿真时长
	Seed     int64         // 随机种子,决定可复现性
	Rules    *RuleSet      // 超时起点规则集合
}

func (c Config) validate() error {
	switch {
	case c.Workers < 1:
		return errors.New("poolq: Workers 必须 >= 1")
	case c.Timeout <= 0:
		return errors.New("poolq: Timeout 必须 > 0")
	case c.Rate <= 0:
		return errors.New("poolq: Rate 必须 > 0")
	case c.Service <= 0:
		return errors.New("poolq: Service 必须 > 0")
	case c.Duration <= 0:
		return errors.New("poolq: Duration 必须 > 0")
	case c.Rules == nil:
		return errors.New("poolq: Rules 不能为空")
	}
	cap := float64(c.Workers) / c.Service.Seconds()
	if c.Rate >= cap {
		return fmt.Errorf("poolq: 到达率 %.1f/s 不低于服务容量 %.1f/s,队列无稳态,占比不可比", c.Rate, cap)
	}
	return nil
}

// Bucket 是等待分布直方图的一桶:[Lo,Hi),Hi<0 表示 +∞。
type Bucket struct {
	Lo, Hi time.Duration
	N      int
}

// Stats 是一次仿真的结果。
type Stats struct {
	Total    int // 到达总数
	Admitted int // 完成服务数

	// 两类超时分开统计:排队阶段超时被拒(等待恒等于 T)与出队后执行
	// 超时(排队等待任意),混在一桶会掩盖截断与长尾的差别。
	QueueTimeouts int // 排队阶段超时被拒
	ExecTimeouts  int // 出队后执行超时(响应边界计数,worker 仍跑完服务)

	WaitP50 time.Duration // 已受理请求的排队等待分位
	WaitP95 time.Duration
	WaitP99 time.Duration
	WaitMax time.Duration

	RejectWaitMin time.Duration // 排队超时请求的等待范围(入队起算下恒等于 T)
	RejectWaitMax time.Duration
	KillWaitMin   time.Duration // 执行超时请求的排队等待范围(出队起算下分散)
	KillWaitMax   time.Duration

	Hist []Bucket // 全体请求的排队等待直方图
}

// TimedOut 返回超时请求总数。
func (s *Stats) TimedOut() int { return s.QueueTimeouts + s.ExecTimeouts }

// TimeoutPct 返回超时请求占比(百分比)。
func (s *Stats) TimeoutPct() float64 {
	if s.Total == 0 {
		return 0
	}
	return 100 * float64(s.TimedOut()) / float64(s.Total)
}

const (
	stWaiting = iota // 在队列中
	stDone           // 已出队(受理或已离场)
	stGone           // 已在队列中超时被移除
)

type req struct {
	arrival  time.Duration
	deadline time.Duration // 排队截止时刻;<0 表示排队无截止
	svc      time.Duration
	wait     time.Duration // 出队时的排队等待
	state    int
	counted  bool // 出队起算下已按执行超时计过一次拒绝
}

const (
	evCompletion   = iota // 服务完成,释放 worker
	evQueueTimeout        // 排队超时(入队起算)
	evExecTimeout         // 执行超时(出队起算):只记拒绝,worker 仍跑完服务
)

type ev struct {
	t    time.Duration
	r    *req
	kind int
}

type evHeap []ev

func (h evHeap) Len() int           { return len(h) }
func (h evHeap) Less(i, j int) bool { return h[i].t < h[j].t }
func (h evHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *evHeap) Push(x any)        { *h = append(*h, x.(ev)) }
func (h *evHeap) Pop() any {
	old := *h
	n := len(old)
	e := old[n-1]
	*h = old[:n-1]
	return e
}

// Simulate 跑一次离散事件仿真。到达为泊松过程,服务时长为指数分布。
func Simulate(cfg Config) (*Stats, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	rng := rand.New(rand.NewSource(cfg.Seed))
	svcOf := func() time.Duration {
		return time.Duration(rng.ExpFloat64() * float64(cfg.Service))
	}
	var evs evHeap
	var queue []*req
	head := 0 // queue[head:] 为有效部分
	busy := 0
	st := &Stats{}
	var admits, rejects, kills []time.Duration

	arrivalsOpen := true
	nextArr := time.Duration(rng.ExpFloat64() / cfg.Rate * float64(time.Second))

	// admit 把队首仍有效的请求送上空闲 worker。
	admit := func(now time.Duration) {
		for head < len(queue) {
			r := queue[head]
			if r.state != stWaiting {
				head++
				continue
			}
			if busy >= cfg.Workers {
				return
			}
			head++
			busy++
			r.state = stDone
			r.wait = now - r.arrival
			if r.deadline < 0 && r.svc > cfg.Timeout {
				// 出队起算:出队后 T 时刻判定执行超时。超时在响应边界
				// 计数,不杀在途工作——worker 仍持有到服务跑完,负载不
				// 因此卸载,这正是排队等待出现长尾的原因。
				heap.Push(&evs, ev{t: now + cfg.Timeout, r: r, kind: evExecTimeout})
			}
			heap.Push(&evs, ev{t: now + r.svc, r: r, kind: evCompletion})
		}
	}

	for {
		next := nextArr
		if !arrivalsOpen {
			next = -1
		}
		if evs.Len() > 0 && (next < 0 || evs[0].t < next) {
			next = evs[0].t
		}
		if next < 0 {
			break
		}
		now := next

		if arrivalsOpen && nextArr == now {
			r := &req{arrival: now, svc: svcOf(), state: stWaiting}
			st.Total++
			// 计时起点由入队时所在段决定,之后不再变更。
			if cfg.Rules.startAt(len(queue)-head) == StartEnqueue {
				r.deadline = now + cfg.Timeout
				heap.Push(&evs, ev{t: r.deadline, r: r, kind: evQueueTimeout})
			} else {
				r.deadline = -1
			}
			queue = append(queue, r)
			nextArr = now + time.Duration(rng.ExpFloat64()/cfg.Rate*float64(time.Second))
			if nextArr > cfg.Duration {
				arrivalsOpen = false
			}
			admit(now)
			continue
		}

		e := heap.Pop(&evs).(ev)
		switch e.kind {
		case evCompletion:
			busy--
			if !e.r.counted {
				st.Admitted++
				admits = append(admits, e.r.wait)
			}
			admit(now)
		case evExecTimeout:
			e.r.counted = true
			st.ExecTimeouts++
			kills = append(kills, e.r.wait)
		case evQueueTimeout:
			if e.r.state == stWaiting {
				e.r.state = stGone
				st.QueueTimeouts++
				rejects = append(rejects, now-e.r.arrival)
			}
		}
	}

	sort.Slice(admits, func(i, j int) bool { return admits[i] < admits[j] })
	if len(admits) > 0 {
		st.WaitP50 = percentile(admits, 0.50)
		st.WaitP95 = percentile(admits, 0.95)
		st.WaitP99 = percentile(admits, 0.99)
		st.WaitMax = admits[len(admits)-1]
	}
	if len(rejects) > 0 {
		sort.Slice(rejects, func(i, j int) bool { return rejects[i] < rejects[j] })
		st.RejectWaitMin = rejects[0]
		st.RejectWaitMax = rejects[len(rejects)-1]
	}
	if len(kills) > 0 {
		sort.Slice(kills, func(i, j int) bool { return kills[i] < kills[j] })
		st.KillWaitMin = kills[0]
		st.KillWaitMax = kills[len(kills)-1]
	}
	all := append(append(append([]time.Duration{}, admits...), rejects...), kills...)
	st.Hist = histogram(cfg.Timeout, all)
	return st, nil
}

// percentile 按最近秩法取分位,ws 必须已升序排序。
func percentile(ws []time.Duration, p float64) time.Duration {
	i := int(math.Ceil(p*float64(len(ws)))) - 1
	if i < 0 {
		i = 0
	}
	return ws[i]
}

// histogram 以 T/10 为桶宽统计到 T,之后按 [T,2T) [2T,4T) [4T,8T) [8T,+∞)
// 合并,便于同时看清截断(T 处的原子质量)与长尾。
func histogram(t time.Duration, ws []time.Duration) []Bucket {
	var edges []time.Duration
	for i := 1; i <= 10; i++ {
		edges = append(edges, t*time.Duration(i)/10)
	}
	edges = append(edges, 2*t, 4*t, 8*t)
	bs := make([]Bucket, 0, len(edges)+1)
	lo := time.Duration(0)
	for _, hi := range edges {
		bs = append(bs, Bucket{Lo: lo, Hi: hi})
		lo = hi
	}
	bs = append(bs, Bucket{Lo: lo, Hi: -1})
	for _, w := range ws {
		i := sort.Search(len(bs), func(i int) bool { return bs[i].Hi < 0 || w < bs[i].Hi })
		bs[i].N++
	}
	return bs
}

// ErlangC 返回 M/M/c 无放弃稳态模型下 P(排队等待 > t):Erlang C 公式
// 乘以指数衰减项。要求 rate < workers*mu。注意它假设排队者永不放弃,
// 用于预测入队起算的超时占比会系统性偏高(见 ErlangA)。
func ErlangC(workers int, rate, mu float64, t time.Duration) float64 {
	a := rate / mu
	// Erlang B 递归,数值稳定。
	b := 1.0
	for n := 1; n <= workers; n++ {
		b = a * b / (float64(n) + a*b)
	}
	rho := a / float64(workers)
	c := b / (1 - rho*(1-b))
	return c * math.Exp(-(float64(workers)*mu-rate)*t.Seconds())
}

// ErlangA 返回 M/M/c+M(Erlang A,放弃模型)稳态下的放弃概率:每个排队
// 请求以速率 theta 独立放弃。入队起算(放弃速率 = 1/T)的超时请求占比
// 应以它为理论预测;它与 Erlang C 之差正是"截断自我卸载"的幅度。
func ErlangA(workers int, rate, mu, theta float64) float64 {
	a := rate / mu
	// term_k = (a^c/c!)·∏_{j=1}^k rate/(cμ+jθ),k=0 起。
	term := 1.0
	for n := 1; n <= workers; n++ {
		term *= a / float64(n)
	}
	// sumHead = Σ_{n=0}^{c-1} a^n/n!
	sumHead, t := 1.0, 1.0
	for n := 1; n < workers; n++ {
		t *= a / float64(n)
		sumHead += t
	}
	// 尾部:π_{c+k} 的未归一项与加权的 E[Q] 分子。
	tailSum, qSum := term, 0.0
	for k := 1; ; k++ {
		term *= rate / (float64(workers)*mu + float64(k)*theta)
		tailSum += term
		qSum += float64(k) * term
		if term < 1e-15*tailSum {
			break
		}
	}
	z := sumHead + tailSum
	// P(放弃) = θ·E[Q]/λ(Little 定律:放弃率 = θ·平均队长)
	return theta * (qSum / z) / rate
}
