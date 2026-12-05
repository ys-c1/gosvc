package keysrc

import (
	"bufio"
	"encoding/json"
	"os"
)

// WriteOrderLogJSONL 把订单日志行写成 JSONL。
func WriteOrderLogJSONL(path string, rows []OrderLogRow) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return w.Flush()
}

// ReadOrderLogJSONL 读回订单日志 JSONL。
func ReadOrderLogJSONL(path string) ([]OrderLogRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []OrderLogRow
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var r OrderLogRow
		if err := json.Unmarshal(line, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// WriteJSONL 把任意结构体切片逐行写成 JSONL。
func WriteJSONL[T any](path string, rows []T) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return nil
}

// DuplicateEvent 是“一条重复单”的完整对账记录：间隔、旧键、两笔订单、
// 四条业务规则的去重结果与所在组的占比偏差。
type DuplicateEvent struct {
	GroupID            string                 `json:"group_id"`
	GroupCode          string                 `json:"group_code"`
	Customer           string                 `json:"customer_id"`
	Index              int                    `json:"index"`
	DeltaMS            int64                  `json:"delta_ms"`
	T1MS               int64                  `json:"t1_ms"`
	T2MS               int64                  `json:"t2_ms"`
	PhaseMS            int64                  `json:"phase_ms"`
	LegacyKey1         string                 `json:"legacy_key1"`
	LegacyKey2         string                 `json:"legacy_key2"`
	OrderID1           string                 `json:"order_id_1"`
	OrderID2           string                 `json:"order_id_2"`
	RuleOutcomes       map[string]RuleOutcome `json:"rule_outcomes"`
	RecommendedRule    string                 `json:"recommended_rule"`
	GroupObservedShare float64                `json:"group_observed_share_ms"`
	GroupQFormula      float64                `json:"group_q_formula_ms"`
	GroupDeviationPP   float64                `json:"group_deviation_pp_pp"`
}

// RuleOutcome 是某条业务规则对一个会话两次点击的实跑结果。
type RuleOutcome struct {
	SourceID  string   `json:"source_id"`
	SecondHit bool     `json:"second_cache_hit"`
	Executed  int      `json:"executed"`
	OrderIDs  []string `json:"order_ids"`
}
