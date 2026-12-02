// Package amountv 建模金额字段的版本单位冲突：
// 老接口 v1 的 amount/refund_amount 以元为单位，新接口 v2 沿用同名键却改以分为单位。
//
// 它提供四样东西：
//   - 单位与精确换算（1 元 = 100 分，金额内部一律用整数分表达真值）；
//   - 语义变更字段集合 D 与过渡期双写报文构造（旧名保元、新名显式带 _fen）；
//   - 按名字取字段的重放模型，用来形式化证明“同名不同义必然出错，错误条数=跨版本调用次数”；
//   - 调用日志与独立对账台账的比对引擎，输出每个 (调用方, 字段) 的条数偏差与金额偏差。
//
// 本包只用标准库，可被 analysis/cmd 下的命令与 go test 直接使用。
package amountv

import (
	"encoding/json"
	"math"
	"os"
)

// LoadFields 读取字段目录 JSON。
func LoadFields(path string) (*Fields, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f Fields
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// Unit 是金额在字段线上字面量中的计价单位。
type Unit string

const (
	// Yuan 元：v1 合同单位，1 元 = 100 分。
	Yuan Unit = "yuan"
	// Fen 分：v2 合同单位，整数最小货币单位。
	Fen Unit = "fen"
)

// YuanPerFen 是元与分的换算比。题面的“差了一百倍”就是这个常数。
const YuanPerFen = 100

// VersionUnit 给出某个 API 版本下同名金额字段的线上单位。
// v1 老接口以元为单位，v2 新接口同名改以分为单位。
func VersionUnit(apiVersion string) Unit {
	switch apiVersion {
	case "v2":
		return Fen
	default:
		return Yuan
	}
}

// YuanToFen 把以元为单位、至多两位小数的数值换算成整数分。
// 用 Round 消除 129.99*100 这类浮点误差；本题数据的元值均为两位小数以内。
func YuanToFen(yuan float64) int64 {
	return int64(math.Round(yuan * YuanPerFen))
}

// FenToYuan 把整数分换算成元（展示/聚合用）。
func FenToYuan(fen int64) float64 {
	return float64(fen) / YuanPerFen
}

// rawToFen 把线上字面量 raw 按其声明单位 u 还原为整数分真值。
func rawToFen(raw float64, u Unit) int64 {
	if u == Yuan {
		return YuanToFen(raw)
	}
	return int64(math.Round(raw))
}

// Field 描述一个金额字段在两版之间的合同变化。
type Field struct {
	// Name 是两版共用的同名键，例如 amount。
	Name string `json:"name"`
	// Label 是中文业务名。
	Label string `json:"label"`
	// SemanticChanged 为 true 表示该字段的单位/语义在 v1→v2 之间发生了变更。
	SemanticChanged bool `json:"semantic_changed"`
	// V1Unit 是老接口单位。
	V1Unit Unit `json:"v1_unit"`
	// V2Unit 是新接口单位（同名不同义后的单位）。
	V2Unit Unit `json:"v2_unit"`
	// NewName 是改名消歧后的单位显式键，例如 amount_fen。
	NewName string `json:"new_name"`
	// DualWrite 表示过渡期是否必须双写（语义变更字段才需要）。
	DualWrite bool `json:"dual_write"`
}

// Fields 是字段目录，携带本题的全部字段与变更标记。
type Fields struct {
	YuanPerFen int     `json:"yuan_per_fen"`
	Fields     []Field `json:"fields"`
}

// ChangedFields 返回语义发生变更的字段集合 D。
func (f *Fields) ChangedFields() []Field {
	var out []Field
	for _, fd := range f.Fields {
		if fd.SemanticChanged {
			out = append(out, fd)
		}
	}
	return out
}

// DualWriteSet 返回过渡期必须双写的字段名集合。
// 题目规定该集合的大小等于语义变更字段数；本题参数给定为 2。
func (f *Fields) DualWriteSet() []string {
	chs := f.ChangedFields()
	out := make([]string, 0, len(chs))
	for _, fd := range chs {
		out = append(out, fd.Name)
	}
	return out
}

// DualWritePair 给出一个语义变更字段在过渡期的两个键：
// 旧名 Name 仍承载元语义（老调用方按名字取到的还是元），
// 新名 NewName 承载分语义（新调用方按带单位的名字取分）。
type DualWritePair struct {
	LegacyKey string  `json:"legacy_key"` // 旧名，元
	NewKey    string  `json:"new_key"`    // 新名，分
	TrueFen   int64   `json:"true_fen"`   //  canonical 真值（分）
	YuanValue float64 `json:"yuan_value"` // 旧名下的元值（两位小数）
	FenValue  int64   `json:"fen_value"`  // 新名下的分值
}

// BuildDualWritePair 以 canonical 整数分真值构造一对双写键值。
// 不变量：YuanToFen(YuanValue) == TrueFen == FenValue。
func BuildDualWritePair(fd Field, trueFen int64) DualWritePair {
	yuan := math.Round(FenToYuan(trueFen)*100) / 100
	return DualWritePair{
		LegacyKey: fd.Name,
		NewKey:    fd.NewName,
		TrueFen:   trueFen,
		YuanValue: yuan,
		FenValue:  trueFen,
	}
}

// DualWritePayload 把两个双写键放进同一个响应 map：
//
//	{"amount": 129.99, "amount_fen": 12999}
//
// 老调用方读 amount（元）正确，新调用方读 amount_fen（分）正确，
// 两个键由同一真值派生，不可能漂移。
func DualWritePayload(fd Field, trueFen int64) map[string]any {
	p := BuildDualWritePair(fd, trueFen)
	return map[string]any{
		p.LegacyKey: p.YuanValue,
		p.NewKey:    p.FenValue,
	}
}

// BuggyV2Payload 复现事故状态：v2 只保留同名键，但值已经是分。
//
//	{"amount": 12999}   // 名字叫 amount，语义却是分
//
// 老调用方按名字取到 12999 并按元解释，钱放大 100 倍。
func BuggyV2Payload(fieldName string, trueFen int64) map[string]any {
	return map[string]any{fieldName: trueFen}
}

// HardRenamedPayload 复现“直接改名”：只发带单位的新键，旧名消失。
// 老调用方按旧名取字段会得到 ok=false（缺字段），这就是改名破坏老调用方。
func HardRenamedPayload(newName string, trueFen int64) map[string]any {
	return map[string]any{newName: trueFen}
}

// ExtractByName 模拟调用方“按名字取”：名字里不含单位，取到什么完全取决于
// 服务端在这个版本里给该名字赋予的单位。
func ExtractByName(payload map[string]any, name string) (float64, bool) {
	v, ok := payload[name]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	default:
		return 0, false
	}
}
