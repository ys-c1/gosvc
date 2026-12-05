// Command degrade 产出“降级旧值”分析的全部结构化结果与报告。
//
//	go run ./cmd/degrade          # 写 artifacts/degrade/
//	go run ./cmd/degrade --out X  # 写到指定目录
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gosvc/internal/degrade"
)

type artifact struct {
	Recon       degrade.Recon          `json:"recon"`
	Marker      degrade.MarkerAnalysis `json:"marker"`
	Sets        []degrade.Set          `json:"sets"`
	Params      degrade.MarkerParams   `json:"marker_params"`
	Breakeven   float64                `json:"marker_breakeven_stale_rate"`
	GeneratedAt time.Time              `json:"generated_at"`
}

func main() {
	out := flag.String("out", "artifacts/degrade", "output directory")
	flag.Parse()
	if err := run(*out); err != nil {
		fmt.Fprintln(os.Stderr, "degrade:", err)
		os.Exit(1)
	}
}

func run(out string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	w := degrade.DefaultWindow()
	ages := degrade.DefaultAges()
	recon := degrade.RunRecon(w, ages)
	mp := degrade.DefaultMarkerParams()
	marker := degrade.RunMarkerAnalysis(mp, ages)

	sets := make([]degrade.Set, 0, len(ages))
	for _, a := range ages {
		sets = append(sets, degrade.EligibleSet(a))
	}

	a := artifact{
		Recon: recon, Marker: marker, Sets: sets, Params: mp,
		Breakeven:   degrade.BreakevenStaleRate(mp),
		GeneratedAt: time.Now().UTC(),
	}
	if err := writeJSON(filepath.Join(out, "results.json"), a); err != nil {
		return err
	}
	if err := writeReconCSV(filepath.Join(out, "recon.csv"), recon); err != nil {
		return err
	}
	return writeMarkdown(filepath.Join(out, "REPORT.md"), recon, marker, sets)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644)
}

func writeReconCSV(path string, r degrade.Recon) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fmt.Fprintln(f, "age,interface,in_set,reads,recon_errors,recon_share,pred_exact,lin_pred,share_dev,domain_break")
	for _, g := range r.Groups {
		for _, row := range g.Interfaces {
			fmt.Fprintf(f, "%s,%s,%v,%d,%d,%.6f,%.6f,%.6f,%.4f,%v\n",
				g.AgeHuman, row.InterfaceID, row.InSet, row.Traffic, row.ReconCount,
				row.ReconShare, row.PredShare, row.LinShare, row.ShareDev, row.DomainBreak)
		}
	}
	return nil
}
