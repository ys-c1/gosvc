package ringlab

import "math"

// powInt 计算 base^exp（exp 非负）。
func powInt(base, exp int) int {
	r := 1
	for i := 0; i < exp; i++ {
		r *= base
	}
	return r
}

// LapEdgeRecords 给出第 lap 圈（0 起）单条边上的链路记录数：β^lap。
//
// 证明（圈次指数增长）：设 c_j 为第 j 圈在任一固定边上的调用记录数。
// 第 0 圈是原始慢请求的首遍环遍历，c_0 = 1。慢环口径下每次调用都在
// T=1s 超时，超时后的重试与环上仍在运行的服务端续处理构成下一圈的因果
// 波次；按本实验台的确定性最坏展开，每条圈次记录在下一圈产生 β=2 条
// 记录（一次重试反馈 + 环回路再驱动），故
//
//	c_{j+1} = β · c_j  ⇒  c_j = β^j.
//
// 即调用次数按圈数【指数】增长，底数为重试/反馈分支因子 β。
func LapEdgeRecords(lap, beta int) int { return powInt(beta, lap) }

// EdgeCallTotal 给出一条边在 K 圈中的累计记录数：
//
//	N_e(K) = Σ_{j=0}^{K-1} β^j = (β^K − 1)/(β − 1)（β>1）；
//	β=1（无重试线性口径）时 N_e = K。
func EdgeCallTotal(laps, beta int) int {
	if beta == 1 {
		return laps
	}
	return (powInt(beta, laps) - 1) / (beta - 1)
}

// TheoryCounts 是一个实验组的闭式计数（与台账逐行复算对照）。
type TheoryCounts struct {
	GroupID         string    `json:"group_id"`
	Length          int       `json:"ring_length"`
	Laps            int       `json:"laps"`
	Beta            int       `json:"beta"`
	LapSequence     []int     `json:"lap_sequence_per_edge"` // 每圈每边记录数 β^0..β^{K-1}
	PerEdge         []int     `json:"per_edge_calls"`        // 每条边 K 圈累计 N_e
	Total           int       `json:"total_calls"`           // 全环 L 条边合计
	BaselinePerEdge int       `json:"baseline_per_edge"`     // 无重试线性口径：K
	BaselineTotal   int       `json:"baseline_total"`        // L*K = L^2（K=L）
	DeltaPerEdge    []int     `json:"delta_per_edge"`        // N_e - K
	DeltaTotal      int       `json:"delta_total"`           // Total - BaselineTotal
	RatioPerEdge    []float64 `json:"ratio_per_edge"`        // N_e / K
}

// TheoryFor 计算一个组的闭式计数。环对称 + 全边同策略，故各边计数相同。
func TheoryFor(g Group) TheoryCounts {
	k, beta, l := g.Laps, g.Beta, g.Length
	seq := make([]int, k)
	perEdge := make([]int, l)
	delta := make([]int, l)
	ratio := make([]float64, l)
	nEdge := EdgeCallTotal(k, beta)
	baseEdge := k // β=1 时每边每圈 1 条，K 圈共 K 条
	for j := 0; j < k; j++ {
		seq[j] = LapEdgeRecords(j, beta)
	}
	for i := 0; i < l; i++ {
		perEdge[i] = nEdge
		delta[i] = nEdge - baseEdge
		ratio[i] = float64(nEdge) / float64(baseEdge)
	}
	total := nEdge * l
	baseTotal := baseEdge * l
	return TheoryCounts{
		GroupID:         g.ID,
		Length:          l,
		Laps:            k,
		Beta:            beta,
		LapSequence:     seq,
		PerEdge:         perEdge,
		Total:           total,
		BaselinePerEdge: baseEdge,
		BaselineTotal:   baseTotal,
		DeltaPerEdge:    delta,
		DeltaTotal:      total - baseTotal,
		RatioPerEdge:    ratio,
	}
}

// ScanRow 是 L=2..10 闭式扫描的一行（只做聚合，不展开逐行台账）。
type ScanRow struct {
	Length          int     `json:"ring_length"`
	Laps            int     `json:"laps_equals_length"`
	PerEdge         int     `json:"per_edge_calls"`
	Total           int     `json:"total_calls"`
	BaselineTotal   int     `json:"linear_baseline_total"`
	DeltaTotal      int     `json:"count_deviation_total"`
	RatioTotal      float64 `json:"amplify_ratio_total"`
	CutSetSize      int     `json:"asyncable_edges"`
	SyncEdgesAfter  int     `json:"sync_edges_after_cut"`
	CutSyncAttempts int     `json:"cut_sync_attempt_records"` // 断环后剩余同步边各 Attempts 次
	CutAsyncRecords int     `json:"cut_async_records"`        // 每条断开边 enqueue+deliver 两行
}

// Scan 对 L=2..maxL 做闭式扫描（K=L，β=2，Attempts=2）。
func Scan(maxL int) []ScanRow {
	rows := make([]ScanRow, 0, maxL-1)
	for l := 2; l <= maxL; l++ {
		g := Group{ID: "SCAN", Length: l, Laps: l, Beta: Beta, Attempts: Attempts, Ring: NewRing(l)}
		t := TheoryFor(g)
		cut := g.Ring.AsyncableEdges()
		cutSet := map[string]bool{}
		for _, e := range cut {
			cutSet[e.ID] = true
		}
		syncLeft := l - len(cut)
		rows = append(rows, ScanRow{
			Length:          l,
			Laps:            l,
			PerEdge:         t.PerEdge[0],
			Total:           t.Total,
			BaselineTotal:   t.BaselineTotal,
			DeltaTotal:      t.DeltaTotal,
			RatioTotal:      math.Round(t.RatioPerEdge[0]*1000) / 1000,
			CutSetSize:      len(cut),
			SyncEdgesAfter:  syncLeft,
			CutSyncAttempts: syncLeft * Attempts,
			CutAsyncRecords: len(cut) * 2,
		})
	}
	return rows
}

// NarrativeThreeLaps 复现题面叙述“两个服务各转三圈”：L=2 时额外取 K=3
// 的一圈序列（正式四组口径 K=L=2；此处作为叙述校准）。
func NarrativeThreeLaps() []int {
	seq := make([]int, 3)
	for j := 0; j < 3; j++ {
		seq[j] = LapEdgeRecords(j, Beta)
	}
	return seq // [1 2 4]：第 1/2/3 圈每条边的记录数
}
