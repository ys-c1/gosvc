package bodylimit

import (
	"fmt"
	"sort"
	"time"
)

// LengthClass 是流量长度分布中的一个显式类别（用计数表示权重，可逐类手算）。
type LengthClass struct {
	Label string `json:"label"`
	Bytes int64  `json:"bytes"`
	Count int    `json:"count"`
	Legal bool   `json:"legal"` // 是否属于业务承认的合法报文
	Note  string `json:"note,omitempty"`
}

// DefaultMix 是区间反解使用的显式流量混合（每 1000 条）：
// 覆盖常见小报文、题面两个示例长度（64/256 KiB）以及超过最大合法长度的非法尾部。
// 合法报文的最大长度 M_max = 256 KiB（题面示例中的最大合法报文）。
func DefaultMix() []LengthClass {
	return []LengthClass{
		{Label: "small-2K", Bytes: 2 * KiB, Count: 550, Legal: true, Note: "常见小请求"},
		{Label: "mid-16K", Bytes: 16 * KiB, Count: 200, Legal: true, Note: "中等 JSON"},
		{Label: "sample-64K", Bytes: 64 * KiB, Count: 150, Legal: true, Note: "题面示例报文一"},
		{Label: "legal-max-256K", Bytes: 256 * KiB, Count: 70, Legal: true, Note: "题面示例报文二/最大合法长度 M_max"},
		{Label: "oversize-512K", Bytes: 512 * KiB, Count: 20, Legal: false, Note: "超过契约的大包"},
		{Label: "oversize-1M", Bytes: 1024 * KiB, Count: 10, Legal: false, Note: "异常/慢上传尾部"},
	}
}

// MixTotal 返回混合总条数与合法条数。
func MixTotal(mix []LengthClass) (total, legal int) {
	for _, c := range mix {
		total += c.Count
		if c.Legal {
			legal += c.Count
		}
	}
	return
}

// MaxLegalBytes 返回合法报文中的最大长度 M_max；没有合法类时返回 0。
func MaxLegalBytes(mix []LengthClass) int64 {
	var m int64
	for _, c := range mix {
		if c.Legal && c.Bytes > m {
			m = c.Bytes
		}
	}
	return m
}

// SweepPoint 是一个上限 L 下的截断率配对点。
type SweepPoint struct {
	LimitBytes    int64   `json:"limit_bytes"`
	LimitKiB      float64 `json:"limit_kib"`
	TruncAll      int     `json:"trunc_all"`   // 全部流量中被切条数
	TruncLegal    int     `json:"trunc_legal"` // 合法流量中被切条数
	TauAll        float64 `json:"tau_all"`     // 全流量截断率 P(M>L)
	TauLegal      float64 `json:"tau_legal"`   // 合法流量截断率 P_legal(M>L)
	AcceptedAll   int     `json:"accepted_all"`
	AcceptedLegal int     `json:"accepted_legal"`
}

// SweepLimits 计算给定上限网格上的截断率曲线 τ(L)=P(M>L)。
// 边界约定与 SliceAtLimit 一致：M == L 不切。
func SweepLimits(mix []LengthClass, limits []int64) []SweepPoint {
	total, legal := MixTotal(mix)
	pts := make([]SweepPoint, 0, len(limits))
	for _, L := range limits {
		p := SweepPoint{LimitBytes: L, LimitKiB: float64(L) / float64(KiB)}
		for _, c := range mix {
			if c.Bytes > L {
				p.TruncAll += c.Count
				if c.Legal {
					p.TruncLegal += c.Count
				}
			}
		}
		p.AcceptedAll = total - p.TruncAll
		p.AcceptedLegal = legal - p.TruncLegal
		if total > 0 {
			p.TauAll = float64(p.TruncAll) / float64(total)
		}
		if legal > 0 {
			p.TauLegal = float64(p.TruncLegal) / float64(legal)
		}
		pts = append(pts, p)
	}
	return pts
}

// DefaultLimitGrid 是区间扫描使用的上限档（KiB）。
func DefaultLimitGrid() []int64 {
	return []int64{
		2 * KiB, 8 * KiB, 16 * KiB, 32 * KiB, 64 * KiB,
		128 * KiB, 192 * KiB, 256 * KiB, 384 * KiB, 512 * KiB, 768 * KiB, 1024 * KiB,
	}
}

// InvertBudget 在扫描网格上反解：满足 τ(L) ≤ tauMax 的最小上限。
// legalOnly=true 时只统计合法流量的截断率（题面「区间下界由最大合法报文长度决定」）。
// 返回 (最小上限, 对应扫描点, 是否找到)。
func InvertBudget(mix []LengthClass, grid []int64, tauMax float64, legalOnly bool) (int64, SweepPoint, bool) {
	pts := SweepLimits(mix, grid)
	for _, p := range pts { // grid 假定升序
		tau := p.TauAll
		if legalOnly {
			tau = p.TauLegal
		}
		if tau <= tauMax+1e-12 {
			return p.LimitBytes, p, true
		}
	}
	return 0, SweepPoint{}, false
}

// QuantileLimit 返回连续分布口径下满足 P(M ≤ L) ≥ q 的最小 L（取类别长度档）。
// 对离散类别，即累积计数首次达到 q*N 的那个类别的长度。
func QuantileLimit(mix []LengthClass, q float64, legalOnly bool) int64 {
	type cls struct {
		bytes int64
		count int
	}
	var cs []cls
	denom := 0
	for _, c := range mix {
		if legalOnly && !c.Legal {
			continue
		}
		cs = append(cs, cls{c.Bytes, c.Count})
		denom += c.Count
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].bytes < cs[j].bytes })
	need := int(q*float64(denom)+0.999999) + 0
	cum := 0
	for _, c := range cs {
		cum += c.count
		if cum >= need {
			return c.bytes
		}
	}
	if len(cs) > 0 {
		return cs[len(cs)-1].bytes
	}
	return 0
}

// ResourceBudget 是上限上界的资源口径：慢客户端最小发送速率、连接占用预算、
// 单连接内存预算与并发槽位/总内存预算。
type ResourceBudget struct {
	MinSendBPS int64         `json:"min_send_bps"` // 最慢合法/可疑发送速率（字节/秒）
	HoldBudget time.Duration `json:"hold_budget"`  // 单连接读体占用时间上限
	MemPerConn int64         `json:"mem_per_conn"` // 单连接缓冲上限（即上限本身的内存上界）
	ConnSlots  int           `json:"conn_slots"`   // 网关并发连接槽
	MemBudget  int64         `json:"mem_budget"`   // 可用于请求体缓冲的总内存
}

// DefaultResourceBudget 给出报告中使用的一组显式工程预算（可用真实 P1 速率校准）。
func DefaultResourceBudget() ResourceBudget {
	return ResourceBudget{
		MinSendBPS: 64 * KiB,        // 64 KiB/s 的慢上传（弱网/跨地域）
		HoldBudget: 8 * time.Second, // 单连接读体占用预算 8s
		MemPerConn: 1 * MiB,         // 单连接最多缓冲 1 MiB
		ConnSlots:  512,
		MemBudget:  256 * MiB, // 512 槽 × 512KiB = 256MiB
	}
}

// HoldUpperLimit 由占用时间预算反解：L ≤ b_min · T_hold。
func (b ResourceBudget) HoldUpperLimit() int64 {
	return int64(float64(b.MinSendBPS) * b.HoldBudget.Seconds())
}

// FleetMemUpperLimit 由总内存/并发槽反解：L ≤ MemBudget / ConnSlots。
func (b ResourceBudget) FleetMemUpperLimit() int64 {
	if b.ConnSlots <= 0 {
		return b.MemPerConn
	}
	return b.MemBudget / int64(b.ConnSlots)
}

// ResourceUpperLimit 是资源口径给出的上限上界（取三者最小）。
func (b ResourceBudget) ResourceUpperLimit() int64 {
	u := b.HoldUpperLimit()
	if b.MemPerConn < u {
		u = b.MemPerConn
	}
	if fm := b.FleetMemUpperLimit(); fm < u {
		u = fm
	}
	return u
}

// FeasibleInterval 是「零合法截断」要求下上限的可配区间：
//
//	下界 L_low  = M_max（最大合法报文长度；L<M_max 则至少有 M_max 类合法报文必被切）
//	上界 L_high = 资源预算反解的最小上界（占用时间/单连内存/舰队内存）
//
// 推荐设置点取下界 L* = M_max：它是满足零合法截断的最小上限，
// 因而把慢请求占用与内存代价压到最低；超过 L_high 则资源预算被突破。
type FeasibleInterval struct {
	MMax          int64  `json:"m_max"`
	LLow          int64  `json:"l_low"`
	LHigh         int64  `json:"l_high"`
	Recommended   int64  `json:"recommended"`
	HoldUpper     int64  `json:"hold_upper"`
	MemConnUpper  int64  `json:"mem_conn_upper"`
	FleetMemUpper int64  `json:"fleet_mem_upper"`
	Feasible      bool   `json:"feasible"`
	Note          string `json:"note"`
}

func DeriveInterval(mix []LengthClass, b ResourceBudget) FeasibleInterval {
	mMax := MaxLegalBytes(mix)
	hi := b.ResourceUpperLimit()
	fi := FeasibleInterval{
		MMax: mMax, LLow: mMax, Recommended: mMax, LHigh: hi,
		HoldUpper: b.HoldUpperLimit(), MemConnUpper: b.MemPerConn,
		FleetMemUpper: b.FleetMemUpperLimit(), Feasible: mMax <= hi,
	}
	switch {
	case mMax == 0:
		fi.Note = "混合中没有合法类，无法确定下界"
	case !fi.Feasible:
		fi.Note = fmt.Sprintf("资源上界 %d 小于最大合法长度 %d：必须先放宽占用/内存预算或提高慢客户端速率假设", hi, mMax)
	default:
		fi.Note = fmt.Sprintf("零合法截断区间 [%d, %d] 字节（[%dKiB, %dKiB]）；推荐取下界 %dKiB",
			mMax, hi, mMax/KiB, hi/KiB, mMax/KiB)
	}
	return fi
}

// OccupancyPrediction 给出定速发送下、上限切片在时间上的解析预测：
// 网关在读到 min(M,L) 字节后达到「切点评分」（M>L 时切到 L，否则读完 M）。
func OccupancyPrediction(msgBytes, limit, bps int64) (servedBytes int64, predMS float64) {
	served := msgBytes
	if limit < served {
		served = limit
	}
	if bps <= 0 {
		return served, 0
	}
	return served, float64(served) / float64(bps) * 1000
}
