// Package probeaudit 用确定性虚拟时钟回放「四组探针周期 × 发布记录 × 依赖
// 抖动/故障」，产出可复算的误摘核对结果。
//
// 它不重写判定语义：单实例阈值状态机用 internal/health.ProbeState，
// 集群比例闸门用 internal/health.RatioGuard，区间公式用 health.AllowedBand。
// 输入只有 analysis/data 下两份独立记录（场景常量与发布台账），
// 输出 artifacts/ 下的 JSON/JSONL/Markdown，供 Python 独立复核脚本交叉验算。
package probeaudit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Scenario 是场景输入（舰队、探针时序、依赖事件）。
type Scenario struct {
	ScenarioID string `json:"scenario_id"`
	Title      string `json:"title"`
	Note       string `json:"note"`
	Clock      struct {
		HorizonMS int64  `json:"horizon_ms"`
		TimeUnit  string `json:"time_unit"`
	} `json:"clock"`
	Fleet struct {
		Instances        int     `json:"instances"`
		SlotIDPattern    string  `json:"slot_id_pattern"`
		PhaseStagger     string  `json:"phase_stagger"`
		PhaseRule        string  `json:"phase_rule"`
		FailureThreshold int     `json:"failure_threshold"`
		SuccessThreshold int     `json:"success_threshold"`
		HardCapRatio     float64 `json:"hard_cap_ratio"`
		ProbeResultModel string  `json:"probe_result_model"`
	} `json:"fleet"`
	Probe struct {
		TimeoutMS int64    `json:"timeout_ms"`
		PeriodsMS []int64  `json:"periods_ms"`
		GroupIDs  []string `json:"group_ids"`
	} `json:"probe"`
	DependencyEvents []DepEvent `json:"dependency_events"`
	Warmup           struct {
		InitAfterBornMS int64  `json:"dependency_init_after_born_ms"`
		Description     string `json:"description"`
	} `json:"warmup"`
}

// DepEvent 是一条依赖坏区间（抖动或持续故障）。
type DepEvent struct {
	ID                string `json:"id"`
	Kind              string `json:"kind"` // jitter | outage
	StartMS           int64  `json:"start_ms"`
	EndMS             int64  `json:"end_ms"`
	DurationMS        int64  `json:"duration_ms"`
	ObservedLatencyMS int64  `json:"observed_latency_ms"`
	Description       string `json:"description"`
}

// ReleaseLedger 是部署流水线的发布记录（独立台账）。
type ReleaseLedger struct {
	ReleaseID       string        `json:"release_id"`
	Source          string        `json:"source"`
	Repo            string        `json:"repo"`
	BaseCommit      string        `json:"base_commit"`
	StartedAtMS     int64         `json:"started_at_ms"`
	RolloutStrategy string        `json:"rollout_strategy"`
	TotalBatches    int           `json:"total_batches"`
	BatchSize       int           `json:"batch_size"`
	BatchIntervalMS int64         `json:"batch_interval_ms"`
	DrainOffsetMS   int64         `json:"drain_offset_ms"`
	BornOffsetMS    int64         `json:"born_offset_ms"`
	WarmupMS        int64         `json:"warmup_ms"`
	TimeUnit        string        `json:"time_unit"`
	Note            string        `json:"note"`
	Batches         []Batch       `json:"batches"`
	DrainEvents     []LedgerDrain `json:"drain_events"`
	AddEvents       []LedgerAdd   `json:"add_events"`
}

// Batch 是一个发布批次。
type Batch struct {
	Batch       int      `json:"batch"`
	StartMS     int64    `json:"start_ms"`
	DrainAtMS   int64    `json:"drain_at_ms"`
	BornAtMS    int64    `json:"born_at_ms"`
	WarmUntilMS int64    `json:"warm_until_ms"`
	Slots       []string `json:"slots"`
}

// LedgerDrain 是台账中的计划内旧代摘除记录。
type LedgerDrain struct {
	Slot          string `json:"slot"`
	Batch         int    `json:"batch"`
	DrainedAtMS   int64  `json:"drained_at_ms"`
	OldGeneration string `json:"old_generation"`
}

// LedgerAdd 是台账中的新代出生记录。
type LedgerAdd struct {
	Slot          string `json:"slot"`
	Batch         int    `json:"batch"`
	BornAtMS      int64  `json:"born_at_ms"`
	WarmUntilMS   int64  `json:"warm_until_ms"`
	NewGeneration string `json:"new_generation"`
}

// LoadInputs 从 dataDir 读取 scenario.json 与 release-records.json 并做一致性校验。
func LoadInputs(dataDir string) (*Scenario, *ReleaseLedger, error) {
	sc := &Scenario{}
	if err := readJSON(filepath.Join(dataDir, "scenario.json"), sc); err != nil {
		return nil, nil, err
	}
	led := &ReleaseLedger{}
	if err := readJSON(filepath.Join(dataDir, "release-records.json"), led); err != nil {
		return nil, nil, err
	}
	if err := sc.validate(); err != nil {
		return nil, nil, fmt.Errorf("scenario.json: %w", err)
	}
	if err := led.validate(sc); err != nil {
		return nil, nil, fmt.Errorf("release-records.json: %w", err)
	}
	return sc, led, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("解析 %s: %w", path, err)
	}
	return nil
}

func (sc *Scenario) validate() error {
	if sc.Fleet.Instances <= 0 {
		return fmt.Errorf("fleet.instances 必须为正")
	}
	if sc.Fleet.FailureThreshold <= 0 || sc.Fleet.SuccessThreshold <= 0 {
		return fmt.Errorf("阈值必须为正")
	}
	if len(sc.Probe.PeriodsMS) != 4 {
		return fmt.Errorf("四组探针周期，当前 %d 组", len(sc.Probe.PeriodsMS))
	}
	if len(sc.Probe.GroupIDs) != len(sc.Probe.PeriodsMS) {
		return fmt.Errorf("group_ids 与 periods_ms 数量不一致")
	}
	if sc.Probe.TimeoutMS <= 0 {
		return fmt.Errorf("timeout_ms 必须为正")
	}
	for i, p := range sc.Probe.PeriodsMS {
		if p <= sc.Probe.TimeoutMS {
			return fmt.Errorf("第 %d 组周期 %dms 必须大于超时 %dms（否则检查来不及完成）", i, p, sc.Probe.TimeoutMS)
		}
	}
	if len(sc.DependencyEvents) == 0 {
		return fmt.Errorf("至少需要一条依赖事件")
	}
	for _, e := range sc.DependencyEvents {
		if e.EndMS <= e.StartMS {
			return fmt.Errorf("依赖事件 %s 区间非法", e.ID)
		}
	}
	return nil
}

func (led *ReleaseLedger) validate(sc *Scenario) error {
	n := sc.Fleet.Instances
	if len(led.DrainEvents) != n {
		return fmt.Errorf("drain_events=%d，应为舰队规模 %d", len(led.DrainEvents), n)
	}
	if len(led.AddEvents) != n {
		return fmt.Errorf("add_events=%d，应为舰队规模 %d", len(led.AddEvents), n)
	}
	wantSlots := map[string]bool{}
	for i := 0; i < n; i++ {
		wantSlots[fmt.Sprintf(sc.Fleet.SlotIDPattern, i)] = true
	}
	seen := map[string]bool{}
	for _, d := range led.DrainEvents {
		if !wantSlots[d.Slot] {
			return fmt.Errorf("台账含未知槽位 %s", d.Slot)
		}
		if seen[d.Slot] {
			return fmt.Errorf("槽位 %s 重复 drain 记录", d.Slot)
		}
		seen[d.Slot] = true
	}
	if len(led.Batches) != led.TotalBatches || led.TotalBatches == 0 {
		return fmt.Errorf("batches 与 total_batches 不一致")
	}
	return nil
}

// SlotID 返回第 i 个槽位的 ID。
func (sc *Scenario) SlotID(i int) string { return fmt.Sprintf(sc.Fleet.SlotIDPattern, i) }
