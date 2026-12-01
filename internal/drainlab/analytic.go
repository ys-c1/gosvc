package drainlab

// analytic.go 用区间/集合谓词独立计算漏接集合，与 sim.go 的事件回放是两条
// 不同代码路径：这里不推进事件队列，只对每条长轮询写不等式。
// 测试会在固定场景与随机台账上交叉核对两者。

// AnalyticBuggyCutIDs 反序策略的解析漏接集合：
// 长轮询在截止 C=D 前被旧监听接受（a <= C，同刻按接受处理），
// 且自然完成时刻 a+P > C —— 两个条件同时成立则必然在拆连时被切。
func AnalyticBuggyCutIDs(rows []Row, pollMS, capMS int64) []string {
	var ids []string
	for _, r := range rows {
		if r.Kind != KindLong {
			continue
		}
		a := r.OffsetMS
		if a <= capMS && a+pollMS > capMS {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// AnalyticCorrectCutIDs 正序策略的解析漏接集合：
// T0 先关监听，只有 a < 0 的战前连接在册；其中 a+P > capMS 的会被截止强切。
func AnalyticCorrectCutIDs(rows []Row, pollMS, capMS int64) []string {
	var ids []string
	for _, r := range rows {
		if r.Kind != KindLong {
			continue
		}
		a := r.OffsetMS
		if a < 0 && a+pollMS > capMS {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// RequiredDeadlineMS 反解「零漏接所需的排空上限」的精确值：
// 正序关监听后，在册连接（a<0 的长轮询）的最大自然完成时刻相对 T0 的偏移。
// 即 D_req = max_{在册 i}(a_i + P_i)。工程取值再叠写回包/调度余量 slack。
func RequiredDeadlineMS(rows []Row, pollMS int64) int64 {
	var req int64
	has := false
	for _, r := range rows {
		if r.Kind != KindLong || r.OffsetMS >= 0 {
			continue
		}
		e := r.OffsetMS + pollMS
		if !has || e > req {
			req = e
			has = true
		}
	}
	return req
}

// SafeBoundMS 是可直接配置的保守上限规则：D* = P_max + slack。
// 它不依赖具体到达时刻——最坏情况是最长轮询恰好在 T0 前一刻建立，
// 其剩余寿命就接近 P_max。这说明上限由【最长轮询时长】决定。
func SafeBoundMS(maxPollMS, slackMS int64) int64 {
	return maxPollMS + slackMS
}

// FleetRuleResult 是混合舰队按某种上限规则 sizing 后的漏接计数。
type FleetRuleResult struct {
	Rule         string  `json:"rule"` // max-poll | average-poll
	BoundMS      float64 `json:"bound_ms"`
	CutCount     int     `json:"cut_count"`
	CutDurations []int64 `json:"cut_durations_ms"`
}

// EvaluateFleetRule 评估「按最长时长定上限」与「按平均时长定上限」两种规则。
// 模型取最坏到达：每条轮询都在 T0 前一刻建立（剩余寿命≈自身时长），
// 于是时长 > 上限的轮询必被切。
func EvaluateFleetRule(f Fleet, rule string) FleetRuleResult {
	avg := AvgMS(f.Durations)
	mx := MaxMS(f.Durations)
	res := FleetRuleResult{Rule: rule}
	switch rule {
	case "max-poll":
		res.BoundMS = float64(mx)
	default:
		res.BoundMS = avg
	}
	for _, d := range f.Durations {
		if float64(d) > res.BoundMS {
			res.CutCount++
			res.CutDurations = append(res.CutDurations, d)
		}
	}
	return res
}
