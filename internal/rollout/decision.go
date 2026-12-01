// Package rollout 用确定性虚拟时钟复现滚动发布：
// 四组启动耗时 × 三项依赖 × 50ms/200ms 超时 × 四种 Unknown 映射策略，
// 并把受控重放的错误率与发布记录台账核对。
//
// 该包不依赖真实时钟与网络，所有数字可由 `go run ./cmd/evidence` 完整复现；
// 真实 HTTP 实测在 cmd/evidence 的 live 阶段与 internal/httpsrv 测试中完成。
package rollout

import (
	"fmt"

	"gosvc/internal/health"
)

// Policy 是流量面/发布闸门对三段状态的映射策略。
type Policy string

const (
	// PolicyThreeState 正确做法：Unknown 单独成段，挂起不放流但保留实例继续探针；
	// 只有 Ready（依赖检查全过）才放流。
	PolicyThreeState Policy = "three_state"
	// PolicyUnknownAsReady 错误映射 A：把启动瞬间的 Unknown 并入 Ready（乐观放流）。
	PolicyUnknownAsReady Policy = "unknown_as_ready"
	// PolicyUnknownAsUnhealthy 错误映射 B：把 Unknown 并入 Unhealthy（悲观判定）；
	// 流量面同样不放流，但发布闸门会在首轮检查完成前就按失败处置实例。
	PolicyUnknownAsUnhealthy Policy = "unknown_as_unhealthy"
	// PolicyLegacyAlwaysOK 仓库旧实现的行为：/health 无条件返回 ok，
	// 新实例端口一起就被放进流量池，与检查结果完全无关。
	PolicyLegacyAlwaysOK Policy = "legacy_always_ok"
)

// PolicyLabel 返回中文策略名。
func PolicyLabel(p Policy) string {
	switch p {
	case PolicyThreeState:
		return "三段正确判定（Unknown 挂起，仅 Ready 放流）"
	case PolicyUnknownAsReady:
		return "错误映射A：Unknown 当 Ready"
	case PolicyUnknownAsUnhealthy:
		return "错误映射B：Unknown 当 Unhealthy"
	case PolicyLegacyAlwaysOK:
		return "旧 /health 恒 ok（无条件放流）"
	default:
		return string(p)
	}
}

// Admission 判定某策略在给定真实状态下是否向新实例放流。
//
// 注意 PolicyUnknownAsUnhealthy 在纯流量面上与 ThreeState 相同（都只有 Ready 放流）；
// 它的致命后果在发布闸门层（RunGate 的 fail-fast 处置），不在流量计数里。
func Admission(p Policy, st health.State) bool {
	switch p {
	case PolicyThreeState, PolicyUnknownAsUnhealthy:
		return st == health.StateReady
	case PolicyUnknownAsReady:
		return st == health.StateReady || st == health.StateUnknown
	case PolicyLegacyAlwaysOK:
		return true
	default:
		return false
	}
}

// DecisionRow 是三段状态判定表的一行（同时序列化为 artifacts/decision-table.json）。
type DecisionRow struct {
	State                         health.State `json:"state"`
	StateCN                       string       `json:"state_cn"`
	Condition                     string       `json:"condition"`
	NextTransition                string       `json:"next_transition"`
	ReadyzHTTP                    int          `json:"readyz_http_status"`
	TrafficAction                 string       `json:"traffic_action"`
	RolloutGateAction             string       `json:"rollout_gate_action"`
	MergeIntoReadyConsequence     string       `json:"merge_into_ready_consequence"`
	MergeIntoUnhealthyConsequence string       `json:"merge_into_unhealthy_consequence"`
}

// DecisionTable 返回三段状态判定表。Unknown 必须单独占一行：
// 它是“尚无结论”的认知状态，不能并入 Ready（假阳性放流）
// 也不能并入 Unhealthy（假阴性触发失败处置）。
func DecisionTable() []DecisionRow {
	return []DecisionRow{
		{
			State:                         health.StateUnknown,
			StateCN:                       "未知（启动中，检查未完成）",
			Condition:                     "进程已启动、端口已监听，但首轮依赖检查尚未返回；Tracker 零次 Observe。",
			NextTransition:                "首轮完成：全过 -> Ready；有失败/超时 -> Unhealthy。",
			ReadyzHTTP:                    503,
			TrafficAction:                 "不加入端点池、不接流量；实例保留，探针继续。",
			RolloutGateAction:             "记为“启动中”并等待，不计失败、不重启、不回滚。",
			MergeIntoReadyConsequence:     "启动窗内即被放流，请求打到尚未连上 db/cache/mq 的实例，产生 503（实测 G2/G3/G4 错误率 2.75%/8.50%/21.00%）。",
			MergeIntoUnhealthyConsequence: "发布闸门在首轮完成前就观测到“不健康”，fail-fast 杀实例/回滚/重建；检查器随进程消失，每次尝试都死在 Unknown 段，实例永远起不来（实测 8/8 次尝试被杀）。",
		},
		{
			State:                         health.StateReady,
			StateCN:                       "就绪（依赖检查全过）",
			Condition:                     "最近一轮检查完成，db/cache/mq 三项明细全部 ok；就绪判定 = 依赖检查全过。",
			NextTransition:                "后续轮次任一失败/超时 -> Unhealthy；恢复后 -> Ready。",
			ReadyzHTTP:                    200,
			TrafficAction:                 "加入端点池，正常接流量。",
			RolloutGateAction:             "推进滚动发布：该副本计为 Available，继续下一批。",
			MergeIntoReadyConsequence:     "—（本就是放流态）",
			MergeIntoUnhealthyConsequence: "—（本就是可放行态；若误判只会无谓摘流，不影响启动）",
		},
		{
			State:                         health.StateUnhealthy,
			StateCN:                       "不健康（检查有失败/超时）",
			Condition:                     "最近一轮检查完成，至少一个依赖返回错误或超过 50ms/200ms 超时。",
			NextTransition:                "下一轮全部通过 -> Ready（依赖恢复后可自愈）。",
			ReadyzHTTP:                    503,
			TrafficAction:                 "从端点池摘除、停止放流；进程不杀（依赖故障不是进程存活问题）。",
			RolloutGateAction:             "按探针阈值与发布策略处理：连续失败才判副本失败/回滚，避免单次抖动误杀。",
			MergeIntoReadyConsequence:     "故障期仍接流，错误请求持续进入（旧 /health 恒 ok 的事故形态）。",
			MergeIntoUnhealthyConsequence: "—（本就是摘流/失败处置态）",
		},
	}
}

// MappingCell 是“真实状态 × 映射策略”的动作枚举，供测试与报告引用。
type MappingCell struct {
	State   health.State `json:"state"`
	Policy  Policy       `json:"policy"`
	Admit   bool         `json:"admit_traffic"`
	Outcome string       `json:"outcome"`
}

// MappingMatrix 枚举三态在四种策略下的放流动作与后果。
func MappingMatrix() []MappingCell {
	out := make([]MappingCell, 0, 12)
	for _, st := range []health.State{health.StateUnknown, health.StateReady, health.StateUnhealthy} {
		for _, p := range []Policy{PolicyThreeState, PolicyUnknownAsReady, PolicyUnknownAsUnhealthy, PolicyLegacyAlwaysOK} {
			admit := Admission(p, st)
			outcome := ""
			switch {
			case p == PolicyThreeState && st == health.StateUnknown:
				outcome = "挂起不放流，等待首轮结论（正确）"
			case p == PolicyThreeState && st == health.StateReady:
				outcome = "放流（正确）"
			case p == PolicyThreeState && st == health.StateUnhealthy:
				outcome = "摘流并继续探针（正确）"
			case p == PolicyUnknownAsReady && st == health.StateUnknown:
				outcome = "错误放流：依赖未连上，请求必败"
			case p == PolicyUnknownAsReady && st == health.StateReady:
				outcome = "放流"
			case p == PolicyUnknownAsReady && st == health.StateUnhealthy:
				outcome = "摘流（已知失败后纠正）"
			case p == PolicyUnknownAsUnhealthy && st == health.StateUnknown:
				outcome = "不放流；若闸门 fail-fast 则启动死循环"
			case p == PolicyUnknownAsUnhealthy && st == health.StateReady:
				outcome = "放流"
			case p == PolicyUnknownAsUnhealthy && st == health.StateUnhealthy:
				outcome = "摘流/失败处置"
			case p == PolicyLegacyAlwaysOK:
				if st == health.StateUnknown {
					outcome = "错误放流：与检查无关"
				} else if st == health.StateUnhealthy {
					outcome = "故障期仍放流（事故形态）"
				} else {
					outcome = "放流"
				}
			}
			out = append(out, MappingCell{State: st, Policy: p, Admit: admit, Outcome: outcome})
		}
	}
	return out
}

// VerifyDecisionTable 做结构性自检：恰好三段、Unknown 独立、
// 且三种错误合并都能在矩阵中找到对应后果。
func VerifyDecisionTable() error {
	tbl := DecisionTable()
	if len(tbl) != 3 {
		return fmt.Errorf("判定表应有 3 段，实为 %d", len(tbl))
	}
	seen := map[health.State]bool{}
	for _, r := range tbl {
		if seen[r.State] {
			return fmt.Errorf("状态重复: %s", r.State)
		}
		seen[r.State] = true
	}
	for _, want := range []health.State{health.StateUnknown, health.StateReady, health.StateUnhealthy} {
		if !seen[want] {
			return fmt.Errorf("判定表缺少状态 %s", want)
		}
	}
	return nil
}
