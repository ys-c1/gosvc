// Package warmup 量化「扩容新实例冷启动被瞬时打满，而预热可以挡住冲击」。
//
// 背景与形式化
//
// 限流状态只存在于每个进程自己的内存令牌桶里，集群侧不共享。一台新实例
// 进程刚起来时，本机令牌桶从未消费过：相对这台实例，累计已消费配额为 0，
// 而桶内初始突发额度是满的 C（真实实现 mw.RateLimit 在首次请求时按
// capacity=rate 建满桶；本实验按题面现象取 C=1000=10s 的额度）。
//
// 于是上线后的最初 d 秒里，桶用初始额度替到达流量「垫资」，放行速率被
// 顶到到达速率 λ（λ>R 时桶以净速率 λ-R 消耗）：
//
//	B(0) = C
//	d(Tw) = B(Tw) / (λ - R)
//	O(Tw) = max(0, λ - S) * d(Tw)
//
// 这段时间放行量只由桶容量 C 决定，限流几乎不拦——即「冷启动初始已消费
// 配额为零、前若干秒完全敞开」。题面中「上线十秒就被打满」正对应
// C/(λ-R) 在 λ=200、R=100、C=1000 下的 d=10s。
//
// 预热把这段突发消耗从「入池之后」挪到「入池之前」：实例启动后先被
// 预热门挡在流量池外（网关不把流量切过来，只有健康探针可访问），预热
// Tw 秒内桶按自身速率 R 把初始突发额度预消耗掉，入池瞬间剩余：
//
//	B(Tw) = max(0, C - R*Tw)
//
// 令 B(Tw)=0 得到预热下界 Tw >= C/R；另一方面最慢的一台新实例也要在
// 扩容生效时限 E 之前入池，即 b_max + Tw <= E，得到上界 Tw <= E-b_max。
// 区间 [C/R, E-b_max] 就是预热时长的可用区间，上界由扩容生效时限压住。
//
// 本包提供解析式与 1ms 步长的确定性虚拟时钟仿真，两者互相校验；监控按
// 1s 对齐桶聚合，台账按 100ms 窗口积分，用来复现两者的次数偏差。
package warmup

import (
	"math"
	"time"
)

// LedgerWindowSec 是精确台账的聚合窗口：100ms。
// 稳态每窗放行 R*0.1=10 < S*0.1=12；突发放行 λ*0.1=20 > 12，间距足够，
// 量化不会制造假过载。
const LedgerWindowSec = 0.1

// MonitorBucketSec 是监控采样桶长度：1s 对齐。
const MonitorBucketSec = 1.0

// Spec 是一组扩容实验参数，时间单位为秒。
type Spec struct {
	RatePerSec    float64   // R：本机令牌桶每秒补充量，也是稳态放行上限
	Capacity      float64   // C：桶容量，即冷启动时的初始突发额度
	ServicePerSec float64   // S：单实例可持续处理能力，放行超过 S 即记过载
	OfferedPerSec float64   // λ：负载均衡分给每个在池实例的到达速率
	WarmupSeconds float64   // Tw：预热时长（0 表示不预热）
	DeadlineSec   float64   // E：扩容生效时限，从扩容动作起算
	BootDelays    []float64 // 各新实例相对扩容动作的启动延迟 b_i
	StepSec       float64   // 仿真步长，默认 1ms
	HorizonSec    float64   // 仿真总时长
	OldInstances  int       // 老实例台数（t=0 已在池、桶处于稳态空桶）
}

// DefaultSpec 返回题面场景的 canonical 参数：
// R=100/s、C=1000（=10s 额度）、S=120/s、λ=200/s、
// 老实例 3、新实例 3、启动延迟 0/0.5/1s、生效时限 E=30s、视野 120s。
func DefaultSpec() Spec {
	return Spec{
		RatePerSec:    100,
		Capacity:      1000,
		ServicePerSec: 120,
		OfferedPerSec: 200,
		WarmupSeconds: 0,
		DeadlineSec:   30,
		BootDelays:    []float64{0, 0.5, 1.0},
		StepSec:       0.001,
		HorizonSec:    120,
		OldInstances:  3,
	}
}

// MaxBoot 返回最慢新实例的启动延迟 b_max。
func (s Spec) MaxBoot() float64 {
	m := 0.0
	for _, b := range s.BootDelays {
		if b > m {
			m = b
		}
	}
	return m
}

// ColdQuota 是预热 Tw 秒后入池瞬间桶内剩余的初始突发额度
// B(Tw)=max(0, C-R*Tw)。Tw=0 时等于整个桶容量 C：新实例带着满桶
// 突发额度入池，也就是「已消费配额为零、保护尚未建立」的状态。
func (s Spec) ColdQuota(Tw float64) float64 {
	q := s.Capacity - s.RatePerSec*Tw
	if q < 0 {
		return 0
	}
	return q
}

// BurstSeconds 是入池后剩余突发额度在到达压力下被耗尽的时长：
// 桶以 λ 被取、以 R 补充，净消耗速率 λ-R，故 d=B/(λ-R)。
// B=0 或 λ<=R 时不存在突发耗尽窗口，返回 0。
func (s Spec) BurstSeconds(Tw float64) float64 {
	q := s.ColdQuota(Tw)
	if q == 0 || s.OfferedPerSec <= s.RatePerSec {
		return 0
	}
	return q / (s.OfferedPerSec - s.RatePerSec)
}

// Overload 是单台新实例在突发窗口内的解析过载「次数」（按服务能力
// S 折算的超额请求数）：O(Tw)=max(0,λ-S)·B/(λ-R)。
func (s Spec) Overload(Tw float64) float64 {
	d := s.BurstSeconds(Tw)
	ex := s.OfferedPerSec - s.ServicePerSec
	if ex <= 0 {
		return 0
	}
	return ex * d
}

// LowerBound 是预热时长下界：必须把初始突发额度全部预消耗掉，
// 即 C-R·Tw <= 0 ⇒ Tw >= C/R。
func (s Spec) LowerBound() float64 { return s.Capacity / s.RatePerSec }

// UpperBound 是预热时长上界：最慢的一台也必须赶在扩容生效时限前入池，
// 即 b_max + Tw <= E ⇒ Tw <= E-b_max。
func (s Spec) UpperBound() float64 { return s.DeadlineSec - s.MaxBoot() }

// Interval 返回预热可用区间 [lo, hi] 及是否非空。
func (s Spec) Interval() (lo, hi float64, ok bool) {
	lo, hi = s.LowerBound(), s.UpperBound()
	return lo, hi, hi >= lo
}

// IntervalEmptyBefore 是区间变空的时限临界点：E < C/R + b_max 时
// 不存在既能耗尽突发额度、又能在时限内入池的预热时长。
func (s Spec) IntervalEmptyBefore() float64 {
	return s.LowerBound() + s.MaxBoot()
}

// CapacityByDeadline 统计全部新实例在扩容生效时限 E 之前实际贡献的
// 稳态放行能力：第 i 台在 b_i+Tw 时刻入池，到 E 为止以 R 放行，
// 贡献 R·max(0, E-b_i-Tw)。预热期不接业务流量，这段容量被预热推迟。
func (s Spec) CapacityByDeadline(Tw float64) float64 {
	var sumSeconds float64
	for _, b := range s.BootDelays {
		if left := s.DeadlineSec - b - Tw; left > 0 {
			sumSeconds += left
		}
	}
	return sumSeconds * s.RatePerSec
}

// CapacityLossRatio 是预热相对不预热（Tw=0）在时限内少贡献的容量比例。
func (s Spec) CapacityLossRatio(Tw float64) float64 {
	base := s.CapacityByDeadline(0)
	if base == 0 {
		return 0
	}
	return 1 - s.CapacityByDeadline(Tw)/base
}

// Instance 是一台实例在仿真结束时的台账快照。
type Instance struct {
	ID          string  `json:"id"`
	Cold        bool    `json:"cold"`             // true=本次扩容新增
	BootAt      float64 `json:"boot_at_sec"`      // 启动延迟 b_i
	JoinAt      float64 `json:"join_at_sec"`      // 入池时刻 = b_i + Tw
	SeedTokens  float64 `json:"seed_tokens"`      // 入池瞬间桶内令牌 B(Tw)
	Requested   int     `json:"requested"`        // 入池后到达总数
	Admitted    int     `json:"admitted"`         // 放行总数
	Rejected    int     `json:"rejected"`         // 拒绝总数
	Overload    float64 `json:"overload_exact"`   // 精确台账（100ms 窗口积分）过载次数
	MonitorOver float64 `json:"overload_monitor"` // 监控口径（1s 对齐桶）过载次数
	BurstSec    float64 `json:"burst_sec"`        // 存在过载的台账窗口累计时长
	OverloadEnd float64 `json:"overload_end_sec"` // 过载段终止时刻 ≈ JoinAt+BurstSec
	EndTokens   float64 `json:"end_tokens"`       // 视野结束时桶内令牌
	Saturated   bool    `json:"saturated"`        // 台账过载 > 0
}

// Sample 是监控按 1s 对齐的一个采样桶（实例 × 整秒）。
type Sample struct {
	Group     string  `json:"group"`
	Instance  string  `json:"instance"`
	Second    int     `json:"second"`     // 桶起点（按仿真步数对齐的整秒）
	Offered   int     `json:"offered"`    // 该秒到达
	Admitted  int     `json:"admitted"`   // 该秒放行
	Rejected  int     `json:"rejected"`   // 该秒拒绝
	InService float64 `json:"in_service"` // 该秒内处于在池状态的比例 [0,1]
	Overload  float64 `json:"overload"`   // max(0, 该桶放行 - S*1s)
}

// Result 是一组参数的完整仿真结果。
type Result struct {
	Tw          float64    `json:"warmup_sec"`
	Instances   []Instance `json:"instances"`
	Samples     []Sample   `json:"monitor_samples,omitempty"`
	NewAdmitted int        `json:"new_admitted"`
	NewRejected int        `json:"new_rejected"`
	OldOverload float64    `json:"old_overload_exact"`
	Overload    float64    `json:"overload_exact"`    // 三台新实例台账过载合计
	MonitorOver float64    `json:"overload_monitor"`  // 三台新实例监控过载合计
	MonitorDev  float64    `json:"monitor_deviation"` // MonitorOver - Overload
	SaturatedN  int        `json:"saturated_instances"`
}

// Simulate 以虚拟时钟 1ms 步长回放一组扩容场景。
//
// 老实例在 t=0 已在池、桶处于长期稳态（空桶，放行被 R 封顶）；
// 第 j 台新实例在 b_j+Tw 入池，入池前不接业务流量，入池瞬间桶内
// 令牌恰为解析值 B(Tw)。每个在池实例每秒收到 λ 个请求，请求到达
// 用累加器按步量化（每步 λ·dt 个），令牌逐枚扣减。
//
// 台账：每 100ms 关一个窗口，overload=Σ max(0, 窗口放行数 - S·0.1s)，
// 并把出现正过载的窗口长度计入 BurstSec。
// 监控：按步数对齐到全局整秒桶，overload=max(0, 秒放行数 - S·1s)。
func Simulate(s Spec, group string) Result {
	if s.StepSec <= 0 {
		s.StepSec = 0.001
	}
	if s.OldInstances <= 0 {
		s.OldInstances = 3
	}
	ticksPerSec := int(math.Round(MonitorBucketSec / s.StepSec)) // 1000
	if ticksPerSec < 1 {
		ticksPerSec = 1
	}
	stepsPerLedger := int(math.Round(LedgerWindowSec / s.StepSec)) // 100
	if stepsPerLedger < 1 {
		stepsPerLedger = 1
	}

	nOld := s.OldInstances
	nNew := len(s.BootDelays)
	n := nOld + nNew
	nSec := int(math.Ceil(s.HorizonSec / MonitorBucketSec))

	ids := make([]string, n)
	inst := make([]Instance, n)
	tokens := make([]float64, n)
	active := make([]bool, n)

	for i := 0; i < nOld; i++ {
		ids[i] = "O" + itoa(i+1)
		inst[i] = Instance{ID: ids[i], Cold: false, BootAt: 0, JoinAt: 0, SeedTokens: 0}
		active[i] = true // 老实例已在池，桶为稳态空桶
	}
	for j := 0; j < nNew; j++ {
		i := nOld + j
		b := s.BootDelays[j]
		join := b + s.WarmupSeconds
		seed := s.ColdQuota(s.WarmupSeconds)
		ids[i] = "N" + itoa(j+1)
		inst[i] = Instance{ID: ids[i], Cold: true, BootAt: b, JoinAt: join, SeedTokens: seed}
		tokens[i] = seed
		if join <= 0 {
			active[i] = true
		}
	}

	acc := make([]float64, n)
	fineAdm := make([]int, n)
	overload := make([]float64, n)
	burstSec := make([]float64, n)

	secAdm := make([][]int, n)
	secOff := make([][]int, n)
	secRej := make([][]int, n)
	secService := make([][]float64, n)
	for i := range secAdm {
		secAdm[i] = make([]int, nSec)
		secOff[i] = make([]int, nSec)
		secRej[i] = make([]int, nSec)
		secService[i] = make([]float64, nSec)
	}
	admitted := make([]int, n)
	rejected := make([]int, n)
	requested := make([]int, n)

	steps := int(math.Round(s.HorizonSec / s.StepSec))
	for k := 0; k < steps; k++ {
		t := float64(k) * s.StepSec
		sec := k / ticksPerSec
		if sec >= nSec {
			sec = nSec - 1
		}

		// 入池判定：到达 join 时刻的那个步长起开始接流量。
		for i := 0; i < n; i++ {
			if !active[i] && inst[i].Cold && t+1e-12 >= inst[i].JoinAt {
				active[i] = true
			}
		}

		for i := 0; i < n; i++ {
			if !active[i] {
				continue // 预热中的实例不接业务流量
			}
			secService[i][sec] += s.StepSec

			// 令牌先按时间补充并封顶容量，再处理本步到达的请求。
			tokens[i] += s.RatePerSec * s.StepSec
			if tokens[i] > s.Capacity {
				tokens[i] = s.Capacity
			}

			acc[i] += s.OfferedPerSec * s.StepSec
			arr := int(math.Floor(acc[i] + 1e-12))
			acc[i] -= float64(arr)

			take := 0
			for m := 0; m < arr; m++ {
				if tokens[i] >= 1 {
					tokens[i]--
					take++
				}
			}
			admitted[i] += take
			rejected[i] += arr - take
			requested[i] += arr
			fineAdm[i] += take

			secAdm[i][sec] += take
			secOff[i][sec] += arr
			secRej[i][sec] += arr - take
		}

		// 100ms 台账窗口结账。
		if (k+1)%stepsPerLedger == 0 {
			for i := 0; i < n; i++ {
				adm := fineAdm[i]
				if adm > 0 {
					if over := float64(adm) - s.ServicePerSec*LedgerWindowSec; over > 0 {
						overload[i] += over
						burstSec[i] += LedgerWindowSec
					}
				}
				fineAdm[i] = 0
			}
		}
	}

	res := Result{Tw: s.WarmupSeconds}
	for i := 0; i < n; i++ {
		in := inst[i]
		in.Admitted = admitted[i]
		in.Rejected = rejected[i]
		in.Requested = requested[i]
		in.Overload = overload[i]
		in.MonitorOver = 0 // 下方由监控桶汇总
		in.BurstSec = burstSec[i]
		in.OverloadEnd = in.JoinAt + burstSec[i]
		in.EndTokens = tokens[i]
		in.Saturated = overload[i] > 0
		res.Instances = append(res.Instances, in)
		if in.Cold {
			res.NewAdmitted += admitted[i]
			res.NewRejected += rejected[i]
			res.Overload += overload[i]
			if in.Saturated {
				res.SaturatedN++
			}
		} else {
			res.OldOverload += overload[i]
		}
	}

	// 监控 1s 对齐桶，并把每台的监控过载回填到 Instance.MonitorOver。
	monitorByInst := make(map[string]float64, n)
	for i := 0; i < n; i++ {
		for sec := 0; sec < nSec; sec++ {
			if secService[i][sec] <= 0 {
				continue
			}
			ov := float64(secAdm[i][sec]) - s.ServicePerSec*MonitorBucketSec
			if ov < 0 {
				ov = 0
			}
			sm := Sample{
				Group: group, Instance: ids[i], Second: sec,
				Offered: secOff[i][sec], Admitted: secAdm[i][sec],
				Rejected: secRej[i][sec], InService: math.Min(1, secService[i][sec]),
				Overload: ov,
			}
			res.Samples = append(res.Samples, sm)
			monitorByInst[ids[i]] += ov
			if inst[i].Cold {
				res.MonitorOver += ov
			}
		}
	}
	for i := range res.Instances {
		res.Instances[i].MonitorOver = monitorByInst[res.Instances[i].ID]
	}
	res.MonitorDev = res.MonitorOver - res.Overload
	return res
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [4]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// Gate 是实例的预热状态门：启动后先处于 warming，预热结束才允许进入流量池。
// 零值 Gate（Warmup=0）在 Start 之后立即就绪。
type Gate struct {
	Start  time.Time
	Warmup time.Duration
}

// Phase 返回 now 时刻的阶段：warming 或 serving。
func (g Gate) Phase(now time.Time) string {
	if now.Before(g.Start.Add(g.Warmup)) {
		return "warming"
	}
	return "serving"
}

// Ready 报告 now 时刻是否已过预热期、可以接业务流量。
func (g Gate) Ready(now time.Time) bool { return g.Phase(now) == "serving" }

// Remaining 返回距预热结束的剩余时间；已结束返回 0。
func (g Gate) Remaining(now time.Time) time.Duration {
	if r := g.Start.Add(g.Warmup).Sub(now); r > 0 {
		return r
	}
	return 0
}
