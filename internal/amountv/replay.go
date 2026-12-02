package amountv

import (
	"encoding/json"
	"math"
	"os"
	"strconv"
	"strings"
)

// Observation 是调用日志里的一行：一次跨版本并存期内、某个调用方对某个
// 语义变更字段的一次按名读取观测。每行对应一个字段观测（本题一次调用只
// 触碰一个变更字段：下单流读 amount，退款流读 refund_amount）。
//
// CallerContract 是调用方代码按哪个单位解释取到的数值（老调用方=元，
// 新调用方=分）；ServedUnit 是该次命中的 API 版本给同名键赋予的单位
// （v1=元，v2=分）。真实日志里前者来自调用方登记的合同版本，后者来自
// 命中的端点版本，二者都是可观测事实。
type Observation struct {
	CallID         string  `json:"call_id"`
	Ts             string  `json:"ts,omitempty"`
	Caller         string  `json:"caller"`
	CallerContract Unit    `json:"caller_contract_unit"`
	APIVersion     string  `json:"api_version"`
	ServedUnit     Unit    `json:"served_unit"`
	Flow           string  `json:"flow"` // order=下单/支付流，refund=退款流
	RefID          string  `json:"ref_id"`
	IdemKey        string  `json:"idempotency_key,omitempty"`
	Attempt        int     `json:"attempt"`
	Field          string  `json:"field"`
	Raw            float64 `json:"raw"` // 同名键下的线上原始字面量
}

// ErrorEvent 是一次观测的重放结果。
type ErrorEvent struct {
	Observation
	// Cross 为 true 当且仅当调用方解释单位与服务端编码单位不一致，
	// 也就是一次“跨版本调用”（合同版本与命中版本错位）。
	Cross bool `json:"cross"`
	// TrueYuan 是按服务端单位还原的真值（元）。
	TrueYuan float64 `json:"true_yuan"`
	// BookedYuan 是调用方按自己合同单位解释后入账的金额（元）。
	BookedYuan float64 `json:"booked_yuan"`
	// Wrong 表示这笔金额算错：正金额下与 Cross 等价。
	Wrong bool `json:"wrong"`
	// Factor 是 Booked/True 的语义倍率：元合同读到分字面量为 100（高估百倍），
	// 分合同读到元字面量为 0.01（低估到百分之一）；同版本为 1。
	Factor float64 `json:"factor"`
	// Direction 是误差方向的人话标签。
	Direction string `json:"direction"`
}

// Replay 对一条日志观测做“按名字取数 + 按调用方合同解释”的重放。
func Replay(o Observation) ErrorEvent {
	served := o.ServedUnit
	if served == "" {
		served = VersionUnit(o.APIVersion)
	}
	cross := o.CallerContract != served

	// 统一折算到元：元单位乘数 1，分单位乘数 0.01。
	trueYuan := o.Raw * unitYuanFactor(served)
	bookedYuan := o.Raw * unitYuanFactor(o.CallerContract)

	ev := ErrorEvent{
		Observation: o,
		Cross:       cross,
		TrueYuan:    round2(trueYuan),
		BookedYuan:  round2(bookedYuan),
	}
	switch {
	case !cross:
		ev.Wrong = false
		ev.Factor = 1
		ev.Direction = "same_version_ok"
	case o.Raw == 0:
		// 零金额是唯一的巧合：0 乘任何倍率仍是 0，钱面上看不出错，
		// 但合同语义仍然错位（字段单位歧义本身已成立）。本题数据全部为正金额。
		ev.Wrong = false
		ev.Factor = unitRatio(o.CallerContract, served)
		ev.Direction = "zero_amount_no_money_impact"
	case o.CallerContract == Yuan && served == Fen:
		ev.Wrong = true
		ev.Factor = float64(YuanPerFen) // 100
		ev.Direction = "over_100x_yuan_caller_reads_fen"
	default: // CallerContract == Fen && served == Yuan
		ev.Wrong = true
		ev.Factor = 1 / float64(YuanPerFen) // 0.01
		ev.Direction = "under_100x_fen_caller_reads_yuan"
	}
	return ev
}

// unitYuanFactor 返回“以 u 为单位的 1 个数值”等于多少元。
func unitYuanFactor(u Unit) float64 {
	if u == Fen {
		return 1 / float64(YuanPerFen)
	}
	return 1
}

// unitRatio 返回 caller 解释相对 served 编码的倍率（booked/true）。
func unitRatio(caller, served Unit) float64 {
	return unitYuanFactor(caller) / unitYuanFactor(served)
}

func round2(x float64) float64 {
	return math.Round(x*100) / 100
}

// LoadObservations 读取 JSONL 调用日志（每行一个 Observation）。
func LoadObservations(path string) ([]Observation, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Observation
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var o Observation
		if err := json.Unmarshal([]byte(line), &o); err != nil {
			return nil, &LineError{Line: i + 1, Err: err}
		}
		out = append(out, o)
	}
	return out, nil
}

// LineError 标注 JSONL 解析失败的行号。
type LineError struct {
	Line int
	Err  error
}

func (e *LineError) Error() string {
	return "call-log 第 " + strconv.Itoa(e.Line) + " 行解析失败: " + e.Err.Error()
}

// itoa 是包内统一的整数转字符串（scenario.go 的 ID 填充也用它）。
func itoa(n int) string { return strconv.Itoa(n) }

// TheoremResult 是命题一的机器验证结果。
type TheoremResult struct {
	TotalObservations int  `json:"total_observations"`
	CrossCalls        int  `json:"cross_calls"`         // 跨版本调用（字段观测）数 C_cross
	WrongEvents       int  `json:"wrong_events"`        // 重放判定算错的条数 E
	SameVersionErrors int  `json:"same_version_errors"` // 同版本调用里的错误数（必须为 0）
	ZeroAmountCross   int  `json:"zero_amount_cross"`   // 跨版本但金额为 0 的巧合行
	Equal             bool `json:"error_count_equals_cross_calls"`
}

// VerifyTheorem 对整份日志验证：在正金额前提下，错误事件集合与跨版本调用集合
// 完全相等，因此 E = C_cross 且同版本调用零错误。
func VerifyTheorem(obs []Observation) TheoremResult {
	r := TheoremResult{TotalObservations: len(obs)}
	for _, o := range obs {
		ev := Replay(o)
		if ev.Cross {
			r.CrossCalls++
			if o.Raw == 0 {
				r.ZeroAmountCross++
			}
		}
		if ev.Wrong {
			r.WrongEvents++
		}
		if !ev.Cross && ev.Wrong {
			r.SameVersionErrors++
		}
	}
	// 本题构造的数据全部为正金额：每个跨版本观测都必然算错。
	r.Equal = r.WrongEvents == r.CrossCalls && r.SameVersionErrors == 0 && r.ZeroAmountCross == 0
	return r
}
