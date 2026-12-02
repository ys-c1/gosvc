package amountv

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// ScenarioSpec 是本次对账的确定性场景输入：四个调用方的合同单位、
// 各流量格的同版本背景流量与显式跨版本事件。题面没有提供线上日志，
// 这里的全部数字都是显式常量；生成器只负责把紧凑规格展开成 JSONL 行，
// 不内置任何“预期错误数”。
type ScenarioSpec struct {
	ScenarioID  string `json:"scenario_id"`
	Title       string `json:"title"`
	Note        string `json:"note"`
	WindowStart string `json:"window_start"`
	Parameters  struct {
		// ExampleCrossCounts 是题面指定的示例调用方跨版本调用数：三与十。
		ExampleCrossCounts []int `json:"example_cross_counts"`
		// SemanticChangedFieldCount 是题面指定的语义变更字段数：两个。
		SemanticChangedFieldCount int `json:"semantic_changed_field_count"`
	} `json:"parameters"`
	Callers []CallerSpec `json:"callers"`
}

// CallerSpec 描述一个调用方组。
type CallerSpec struct {
	ID           string     `json:"id"`
	Label        string     `json:"label"`
	ContractUnit Unit       `json:"contract_unit"` // 该调用方代码解释同名字段时使用的单位
	Cells        []CellSpec `json:"cells"`
}

// CellSpec 描述一个 (字段, 流, 命中版本) 流量格。
type CellSpec struct {
	Field string `json:"field"`
	Flow  string `json:"flow"` // order | refund
	// Served 是该格命中的 API 版本；同版本背景格与调用方合同单位一致，
	// Cross 事件所在格的 Served 与合同单位相反（跨版本）。
	Served    string       `json:"served"`
	SameCount int          `json:"same_count"` // 同版本正确调用行数
	YuanCycle []float64    `json:"yuan_cycle"` // 同版本行的真值元序列（循环取值）
	Cross     []CrossEvent `json:"cross"`      // 显式跨版本事件
}

// CrossEvent 是一条显式跨版本调用：Raw 是同名键在服务端版本里的线上字面量，
// 单位由 CellSpec.Served 决定。
type CrossEvent struct {
	RefID   string  `json:"ref_id"`
	Attempt int     `json:"attempt"`
	Raw     float64 `json:"raw"`
	IdemKey string  `json:"idempotency_key,omitempty"`
	CallID  string  `json:"call_id,omitempty"`
}

// LoadScenario 读取场景规格 JSON。
func LoadScenario(path string) (*ScenarioSpec, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s ScenarioSpec
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

var scenarioBaseTime = time.Date(2026, 11, 20, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))

// GenerateObservations 把规格确定性展开为调用日志观测行。
// 输出顺序固定（调用方顺序 → 格顺序 → 同版本行 → 跨版本事件），
// 时间戳按全局行序每 37 秒一条，因此同一份规格每次生成的 JSONL 逐字节一致。
func GenerateObservations(s *ScenarioSpec) []Observation {
	var out []Observation
	globalSeq := 0
	addTs := func() string {
		ts := scenarioBaseTime.Add(time.Duration(globalSeq*37) * time.Second)
		globalSeq++
		return ts.Format(time.RFC3339)
	}
	for _, c := range s.Callers {
		for _, cell := range c.Cells {
			served := VersionUnit(cell.Served)
			// 同版本背景流量：调用方合同单位与服务端单位一致。
			for i := 0; i < cell.SameCount; i++ {
				yuan := cell.YuanCycle[i%len(cell.YuanCycle)]
				raw := yuan
				if served == Fen {
					raw = float64(YuanToFen(yuan))
				}
				out = append(out, Observation{
					CallID:         fmtCallID(c.ID, cell.Field, "same", i),
					Ts:             addTs(),
					Caller:         c.ID,
					CallerContract: c.ContractUnit,
					APIVersion:     cell.Served,
					ServedUnit:     served,
					Flow:           cell.Flow,
					RefID:          fmt.Sprintf("%s-%s-S%04d", shortCaller(c.ID), cell.FieldShort(), i+1),
					Attempt:        1,
					Field:          cell.Field,
					Raw:            raw,
				})
			}
			// 显式跨版本事件。
			for ei, e := range cell.Cross {
				callID := e.CallID
				if callID == "" {
					callID = fmtCallID(c.ID, cell.Field, "cross", ei+1)
				}
				idem := e.IdemKey
				if idem == "" {
					idem = "idem-" + callID
				}
				out = append(out, Observation{
					CallID:         callID,
					Ts:             addTs(),
					Caller:         c.ID,
					CallerContract: c.ContractUnit,
					APIVersion:     cell.Served,
					ServedUnit:     served,
					Flow:           cell.Flow,
					RefID:          e.RefID,
					IdemKey:        idem,
					Attempt:        e.Attempt,
					Field:          cell.Field,
					Raw:            e.Raw,
				})
			}
		}
	}
	return out
}

func fmtCallID(caller, field, kind string, n int) string {
	return "cl-" + shortCaller(caller) + "-" + fieldShort(field) + "-" + kind + "-" + itoaPad(n)
}

// fieldShort 把字段名压成日志 ID 里的短码。
func fieldShort(f string) string {
	switch f {
	case "amount":
		return "amt"
	case "refund_amount":
		return "ref"
	default:
		return f
	}
}

// FieldShort 导出包装（供测试/外部使用）。
func (c CellSpec) FieldShort() string { return fieldShort(c.Field) }

func shortCaller(c string) string {
	switch c {
	case "caller-order-legacy":
		return "g1old"
	case "caller-pay-new":
		return "g2new"
	case "caller-ops-gateway":
		return "g3gw"
	case "caller-dw-sync":
		return "g4dw"
	default:
		return c
	}
}

func itoaPad(n int) string {
	s := itoa(n)
	if len(s) >= 3 {
		return s
	}
	return stringsRepeat("0", 3-len(s)) + s
}

func stringsRepeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

// WriteJSONL 把观测行写成 JSONL（每行一个紧凑 JSON 对象）。
func WriteJSONL(path string, obs []Observation) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	for _, o := range obs {
		if err := enc.Encode(o); err != nil {
			return err
		}
	}
	return nil
}
