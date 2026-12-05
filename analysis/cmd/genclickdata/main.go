// Command genclickdata 由 analysis/data/click-scenario.json 确定性展开四组
// 点击间隔场景，生成 analysis/data/click-pairs.jsonl（4000 个“连点两次”会话）
// 与 analysis/data/identifier-catalog.json（业务唯一标识目录与四条键规则）。
//
//	go run ./analysis/cmd/genclickdata [--data-dir analysis/data]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"gosvc/internal/keysrc"
)

func main() {
	dataDir := flag.String("data-dir", "analysis/data", "数据目录")
	flag.Parse()

	specPath := filepath.Join(*dataDir, "click-scenario.json")
	sc, err := keysrc.LoadScenario(specPath)
	if err != nil {
		fail(err)
	}
	pairs := sc.GeneratePairs()
	pairsPath := filepath.Join(*dataDir, "click-pairs.jsonl")
	if err := keysrc.WritePairsJSONL(pairsPath, pairs); err != nil {
		fail(err)
	}

	catalog := map[string]any{
		"scenario_id":          sc.ScenarioID,
		"identifier_count":     len(keysrc.Catalog),
		"rule_count":           len(keysrc.Rules()),
		"cardinality_identity": "规则数 == 可用业务唯一标识数 == 4",
		"identifiers":          keysrc.Catalog,
		"rule_sources":         keysrc.BusinessSources(),
	}
	catPath := filepath.Join(*dataDir, "identifier-catalog.json")
	if err := writeJSON(catPath, catalog); err != nil {
		fail(err)
	}

	byGroup := map[string]int{}
	for _, p := range pairs {
		byGroup[p.Group]++
	}
	fmt.Printf("场景 %s：生成 %d 个连点会话，写入 %s\n", sc.ScenarioID, len(pairs), pairsPath)
	for _, g := range sc.Groups {
		fmt.Printf("  %-22s %s 会话 %d，间隔规格 %s\n", g.ID, g.Code, byGroup[g.ID], g.Interval.Kind)
	}
	fmt.Printf("业务唯一标识目录 %d 个 → 键来源规则 %d 条，写入 %s\n", len(keysrc.Catalog), len(keysrc.Rules()), catPath)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644)
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "genclickdata 失败: %v\n", err)
	os.Exit(1)
}
