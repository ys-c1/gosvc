package degrade

// 本文件回答第二问：给降级响应加时间标记（as-of 时间 / age / Warning 头），
// 是否“让用户自行判断”成立，以及它把什么代价摆到了台面上。
//
// 两个独立的量：
//
//   - 判断力（judgment）：用户能否把旧值与新值区分开。
//     无标记时，用户无从区分，把每条降级响应当成最新值 → 误判率 = p̂（旧值率）。
//     有标记时，用户按自己的容忍年龄 q 裁决：年龄超过 q 的请求被当作失败/重试，
//     只有年龄 ≤ q 且值恰好已变的那部分才仍会误判 → 误判率 = q·p̂。
//     因此标记严格提升判断力：q < 1 时误判率下降 (1-q)·p̂。这就是“让用户自行判断”
//     可被证明的部分。
//
//   - 信任暴露（exposure）：降级本身被显式告知。
//     无标记时，一次降级响应看上去与正常响应无异（暴露率 0），但错误是隐藏的，
//     被用户发现后按发现系数 γ 计入不信任。
//     有标记时，每一条降级响应都贴了“这是旧值”，于是暴露率 = 1（100% 的降级
//     读数），按暴露系数 δ 计入不信任——不管那条值是否真的旧。
//
// 净信任差：ΔT = γ·(1-q)·p̂ - δ。
// 结论：只有当旧值率 p̂ 足够高（p̂ > δ/(γ(1-q))）时，标记带来的“少误判”才
// 抵得过“暴露降级”的信任损失；在新鲜度本来很好的接口上，加标记反而净降信任。
// 这就是“会暴露系统在降级、影响信任”的可计算形式。

import (
	"fmt"
	"sort"
	"time"
)

// MarkerParams 是信任模型的外部参数，全部显式可调。
type MarkerParams struct {
	Gamma float64 `json:"gamma"` // 隐藏错误被用户发现后计入的不信任系数
	Delta float64 `json:"delta"` // 每条可见“降级中”响应的信任暴露成本
	Q     float64 `json:"q"`     // 用户容忍年龄的分布比例：接受标记年龄的用户占比
}

// DefaultMarkerParams 给出保守取值：发现系数 1，暴露成本 2%，一半用户会看标记。
func DefaultMarkerParams() MarkerParams {
	return MarkerParams{Gamma: 1.0, Delta: 0.02, Q: 0.5}
}

// MarkerRow 是一个接口在一个年龄下加标记前后的对照。
type MarkerRow struct {
	InterfaceID   string  `json:"interface_id"`
	Age           string  `json:"age"`
	StaleRate     float64 `json:"stale_rate"`         // p̂
	MisjudgeNone  float64 `json:"misjudge_no_marker"` // p̂
	MisjudgeMark  float64 `json:"misjudge_marker"`    // q·p̂
	JudgmentGain  float64 `json:"judgment_gain"`      // (1-q)·p̂
	ExposureNone  float64 `json:"exposure_no_marker"` // 0（隐藏）
	ExposureMark  float64 `json:"exposure_marker"`    // 1（每条降级都可见）
	NetTrustDelta float64 `json:"net_trust_delta"`    // γ·judgment_gain - δ·exposure_marker
	MarkerWins    bool    `json:"marker_wins"`
}

// BreakevenStaleRate 返回标记开始净赚信任的旧值率阈值 δ/(γ(1-q))。
func BreakevenStaleRate(p MarkerParams) float64 {
	if p.Gamma <= 0 || p.Q >= 1 {
		return 0
	}
	return p.Delta / (p.Gamma * (1 - p.Q))
}

// MarkerAnalysis 是全部接口 × 四组年龄的标记分析。
type MarkerAnalysis struct {
	Params         MarkerParams `json:"params"`
	BreakevenStale float64      `json:"breakeven_stale_rate"`
	Rows           []MarkerRow  `json:"rows"`
	Summary        struct {
		Total              int     `json:"total"`
		MarkerWins         int     `json:"marker_wins"`
		MarkerLoses        int     `json:"marker_loses"`
		AvgJudgmentGain    float64 `json:"avg_judgment_gain"`
		MaxExposurePenalty float64 `json:"max_exposure_penalty"`
	} `json:"summary"`
}

// RunMarkerAnalysis 对全部接口与四组年龄计算加标记的净信任差。
// staleRate 用精确旧值概率 p̂(A) = 1-e^{-λA}。
func RunMarkerAnalysis(p MarkerParams, ages []time.Duration) MarkerAnalysis {
	if len(ages) == 0 {
		ages = DefaultAges()
	}
	out := MarkerAnalysis{Params: p, BreakevenStale: BreakevenStaleRate(p)}
	for _, age := range ages {
		for _, i := range Interfaces {
			stale := i.ErrorRateExact(age)
			row := MarkerRow{
				InterfaceID:   i.ID,
				Age:           AgeLabel(age),
				StaleRate:     stale,
				MisjudgeNone:  stale,
				MisjudgeMark:  p.Q * stale,
				JudgmentGain:  (1 - p.Q) * stale,
				ExposureNone:  0,
				ExposureMark:  1,
				NetTrustDelta: p.Gamma*(1-p.Q)*stale - p.Delta,
				MarkerWins:    p.Gamma*(1-p.Q)*stale > p.Delta,
			}
			out.Rows = append(out.Rows, row)
		}
	}
	out.Summary.Total = len(out.Rows)
	var gainSum float64
	for _, r := range out.Rows {
		if r.MarkerWins {
			out.Summary.MarkerWins++
		} else {
			out.Summary.MarkerLoses++
		}
		gainSum += r.JudgmentGain
	}
	if len(out.Rows) > 0 {
		out.Summary.AvgJudgmentGain = gainSum / float64(len(out.Rows))
	}
	out.Summary.MaxExposurePenalty = p.Delta
	sort.Slice(out.Rows, func(a, b int) bool {
		if out.Rows[a].Age != out.Rows[b].Age {
			return out.Rows[a].Age < out.Rows[b].Age
		}
		return out.Rows[a].InterfaceID < out.Rows[b].InterfaceID
	})
	return out
}

// FormatMarkerRow 写一行便于阅读的标记分析。
func FormatMarkerRow(r MarkerRow) string {
	verdict := "净降信任"
	if r.MarkerWins {
		verdict = "净增信任"
	}
	return fmt.Sprintf("%-14s age=%-3s stale=%7.4f%% misjudge %7.4f%%→%7.4f%% exposure 0→100%% ΔT=%+7.4f %s",
		r.InterfaceID, r.Age, r.StaleRate*100, r.MisjudgeNone*100, r.MisjudgeMark*100, r.NetTrustDelta, verdict)
}
