package ringlab

import (
	"encoding/csv"
	"os"
	"strconv"
)

func writeCSV(path string, header []string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if err := w.Write(header); err != nil {
		f.Close()
		return err
	}
	for _, r := range rows {
		if err := w.Write(r); err != nil {
			f.Close()
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

func f2(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) }

// WriteGroupsCSV 写四组总表 groups.csv。
func WriteGroupsCSV(path string, res *LabResult) error {
	header := []string{
		"group_id", "ring_length", "laps_equals_length", "timeout_sec", "attempts", "beta",
		"edge_count", "asyncable_edge_count", "cut_set",
		"uncut_ledger_rows", "theory_total_calls", "per_edge_calls",
		"linear_baseline_per_edge", "linear_baseline_total", "count_deviation_total",
		"amplify_ratio_per_edge",
		"cut_sync_attempt_rows", "cut_async_rows",
		"cycle_before_cut", "cycle_after_cut_set", "tree_integrity",
	}
	rows := make([][]string, 0, len(res.Groups))
	for _, g := range res.Groups {
		rows = append(rows, []string{
			g.GroupID, itoa(g.Length), itoa(g.Laps), ftoa(g.TimeoutSec),
			itoa(g.Attempts), itoa(g.Theory.Beta),
			itoa(g.Length), itoa(len(g.AsyncableIDs)), stringsJoin(g.CutSetIDs),
			itoa(g.UncutRows), itoa(g.Theory.Total), itoa(g.Theory.PerEdge[0]),
			itoa(g.Theory.BaselinePerEdge), itoa(g.Theory.BaselineTotal),
			itoa(g.Theory.DeltaTotal), f2(g.Theory.RatioPerEdge[0]),
			itoa(g.CutSyncAttemptRows), itoa(g.CutAsyncRows),
			boolCN(g.CycleBefore), boolCN(g.CycleAfterCutSet), boolCN(g.TreeOK),
		})
	}
	return writeCSV(path, header, rows)
}

// WriteEdgeCountsCSV 写“组 × 边”逐条核对表 edge-counts.csv（题面偏差交付明细）。
func WriteEdgeCountsCSV(path string, devs []EdgeDeviation) error {
	header := []string{
		"group_id", "ring_length", "edge", "from", "to", "role_cn", "kind",
		"asyncable", "in_mandatory_cut_set",
		"recorded_calls", "linear_baseline_calls", "count_deviation", "amplify_ratio",
		"lap_counts_per_edge",
	}
	rows := make([][]string, 0, len(devs))
	for _, d := range devs {
		rows = append(rows, []string{
			d.GroupID, itoa(d.Length), d.Edge, d.From, d.To, d.RoleCN, d.Kind,
			boolCN(d.Asyncable), boolCN(d.Cut),
			itoa(d.Recorded), itoa(d.Baseline), itoa(d.Delta), f2(d.Ratio),
			d.LapCounts,
		})
	}
	return writeCSV(path, header, rows)
}

// WriteScanCSV 写 L=2..10 闭式扫描 length-scan.csv。
func WriteScanCSV(path string, scan []ScanRow) error {
	header := []string{
		"ring_length", "laps_equals_length", "per_edge_calls", "total_calls",
		"linear_baseline_total", "count_deviation_total", "amplify_ratio_total",
		"asyncable_edges_in_cut_set", "sync_edges_after_cut",
		"cut_sync_attempt_records", "cut_async_records",
	}
	rows := make([][]string, 0, len(scan))
	for _, r := range scan {
		rows = append(rows, []string{
			itoa(r.Length), itoa(r.Laps), itoa(r.PerEdge), itoa(r.Total),
			itoa(r.BaselineTotal), itoa(r.DeltaTotal), f2(r.RatioTotal),
			itoa(r.CutSetSize), itoa(r.SyncEdgesAfter),
			itoa(r.CutSyncAttempts), itoa(r.CutAsyncRecords),
		})
	}
	return writeCSV(path, header, rows)
}
