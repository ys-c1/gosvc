package budgetbench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestRunSmoke 用极小配置端到端跑一遍实验，校验产物齐全、
// records.json 可解析且包含 4 方案 × 2 模式的全部结果。
func TestRunSmoke(t *testing.T) {
	cfg := DefaultConfig()
	cfg.OutDir = t.TempDir()
	cfg.Requests = 6
	cfg.Workers = 2
	cfg.WorstN = 2
	cfg.CalibSamples = 32
	cfg.OverheadN = 8
	cfg.Seed = 42

	if err := Run(cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	for _, name := range []string{"records.json", "stress-samples.csv", "worst-case.csv", "table.md"} {
		p := filepath.Join(cfg.OutDir, name)
		if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
			t.Fatalf("产物 %s 缺失或为空: %v", name, err)
		}
	}

	raw, err := os.ReadFile(filepath.Join(cfg.OutDir, "records.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep Report
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("records.json 解析失败: %v", err)
	}
	if len(rep.Stress) != 8 {
		t.Fatalf("stress 统计应为 8 行，实为 %d", len(rep.Stress))
	}
	if len(rep.Worst) != 8 {
		t.Fatalf("worst 统计应为 8 行，实为 %d", len(rep.Worst))
	}
	if len(rep.ModelProof) != 8 {
		t.Fatalf("model proof 应为 8 行，实为 %d", len(rep.ModelProof))
	}
	if len(rep.Intervals) != LayerCount {
		t.Fatalf("区间应为 %d 行，实为 %d", LayerCount, len(rep.Intervals))
	}
	// 确定性证明里 S1 朴素必须是 2400ms，传播必须被钳到 800ms。
	var sawNaiveStack, sawPropCap bool
	for _, p := range rep.ModelProof {
		if p.Scheme == "S1-full-800-each" && p.Mode == "naive-independent" && p.TotalMS == 2400 {
			sawNaiveStack = true
		}
		if p.Scheme == "S1-full-800-each" && p.Mode == "propagated-remaining" && p.TotalMS == 800 {
			sawPropCap = true
		}
	}
	if !sawNaiveStack || !sawPropCap {
		t.Fatalf("确定性证明关键行缺失: naiveStack=%v propCap=%v", sawNaiveStack, sawPropCap)
	}
}
