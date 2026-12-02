// Command gencalldata 读取 analysis/data/scenario.json，确定性展开生成调用日志
// analysis/data/call-log.jsonl。生成过程没有随机数：同样的规格每次产出逐字节相同的文件。
//
//	go run ./analysis/cmd/gencalldata [--scenario analysis/data/scenario.json] [--out analysis/data/call-log.jsonl]
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"gosvc/internal/amountv"
)

func main() {
	scenarioPath := flag.String("scenario", "analysis/data/scenario.json", "场景规格 JSON 路径")
	outPath := flag.String("out", "analysis/data/call-log.jsonl", "输出 JSONL 路径")
	flag.Parse()

	spec, err := amountv.LoadScenario(*scenarioPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "加载场景规格失败: %v\n", err)
		os.Exit(1)
	}
	obs := amountv.GenerateObservations(spec)
	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "创建输出目录失败: %v\n", err)
		os.Exit(1)
	}
	if err := amountv.WriteJSONL(*outPath, obs); err != nil {
		fmt.Fprintf(os.Stderr, "写调用日志失败: %v\n", err)
		os.Exit(1)
	}

	cross := 0
	for _, o := range obs {
		if o.CallerContract != o.ServedUnit {
			cross++
		}
	}
	fmt.Printf("scenario=%s callers=%d observations=%d cross_version=%d\n",
		spec.ScenarioID, len(spec.Callers), len(obs), cross)
	fmt.Printf("wrote %s\n", *outPath)
}
