// fieldcompat 生成必填字段收紧的兼容性论证报告。
package main

import (
	"fmt"
	"os"

	"gosvc/internal/compat"
)

func main() {
	out := "artifacts/fieldcompat-report.md"
	if len(os.Args) > 1 {
		out = os.Args[1]
	}
	p := compat.NewPopulation()
	report := p.Report()
	if err := os.WriteFile(out, []byte(report), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("报告已写入 %s（总体打断比例 %.2f%%，必须保持可选：%v）\n",
		out, p.OverallBreakage()*100, p.MustOptional())
}
