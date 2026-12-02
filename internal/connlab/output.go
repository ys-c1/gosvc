package connlab

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// CallDTO 是报告 JSON 里的调用描述（耗时统一毫秒）。
type CallDTO struct {
	Group       string `json:"group"`
	Name        string `json:"call"`
	Zh          string `json:"zh"`
	DurationMS  int64  `json:"duration_ms"`
	ReadOnly    bool   `json:"read_only"`
	Compensable bool   `json:"compensable"`
	Undo        string `json:"compensation"`
	InMoveSet   bool   `json:"in_move_set"`
}

// ProofDTO 是时间账证明的 JSON 投影。
type ProofDTO struct {
	HoldIdentity              bool      `json:"hold_identity"`
	CanonicalHoldMS           int64     `json:"canonical_hold_ms"`
	CanonicalLocalMS          int64     `json:"canonical_local_ms"`
	CanonicalRemoteMS         int64     `json:"canonical_remote_ms"`
	RemoteSharePct            float64   `json:"canonical_remote_share_pct"`
	ExactRemoteSumZeroLocalMS int64     `json:"exact_remote_sum_zero_local_ms"`
	MovedPreRemoteMS          int64     `json:"moved_pre_remote_outside_conn_ms"`
	MovedConnHoldMS           int64     `json:"moved_conn_hold_ms"`
	MovedConnLocalMS          int64     `json:"moved_conn_local_ms"`
	MovedConnRemoteMS         int64     `json:"moved_conn_remote_stay_ms"`
	HoldReductionMS           int64     `json:"conn_hold_reduction_ms"`
	CanonicalSegments         []Segment `json:"canonical_segments"`
	MovedPreSegments          []Segment `json:"moved_pre_remote_segments"`
	MovedConnSegments         []Segment `json:"moved_conn_segments"`
}

type reportDTO struct {
	Config        map[string]any     `json:"config"`
	Catalog       []CallDTO          `json:"catalog"`
	MoveSet       []string           `json:"move_set_groups"`
	Proof         ProofDTO           `json:"proof"`
	Groups        []GroupStat        `json:"groups"`
	Crossover     []Crossover        `json:"crossover"`
	Architectures []ArchStat         `json:"architectures"`
	Atomicity     []*AtomicityResult `json:"atomicity"`
	Exceptions    []Exception        `json:"exceptions"`
}

// WriteArtifacts 把研究结果写到 outDir：reconciliation.json、
// group_curves.csv、arch_curves.csv、exceptions.csv、timeline.json。
func WriteArtifacts(outDir string, st *Study) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	dto := reportDTO{
		Config: map[string]any{
			"pool_size":            st.Config.PoolSize,
			"watermark_ratio":      st.Config.Watermark,
			"seed":                 st.Config.Seed,
			"window_s":             int(st.Config.Window / time.Second),
			"bucket_s":             int(st.Config.Bucket / time.Second),
			"peak_rate_per_s":      PeakRate(st.Config.Profile),
			"profile_segments":     st.Config.Profile,
			"example_latencies_ms": []int{50, 800},
			"note":                 "到达率曲线为显式声明的晚高峰负载假设; 50ms/800ms 为题目给定示例耗时; 池=20 为题给。",
		},
		MoveSet:       make([]string, 0, len(st.MoveSet)),
		Groups:        st.Groups,
		Crossover:     st.Crossover,
		Architectures: st.Architectures,
		Atomicity:     st.Atomicity,
		Exceptions:    st.Exceptions,
	}
	for _, c := range st.Catalog {
		dto.Catalog = append(dto.Catalog, CallDTO{
			Group: c.Group, Name: c.Name, Zh: c.Zh, DurationMS: c.DurationMS(),
			ReadOnly: c.ReadOnly, Compensable: c.Compensable, Undo: c.Undo,
			InMoveSet: InMoveSet(c),
		})
	}
	for _, c := range st.MoveSet {
		dto.MoveSet = append(dto.MoveSet, c.Group)
	}
	p := st.Proof
	dto.Proof = ProofDTO{
		HoldIdentity:              p.HoldIdentity,
		CanonicalHoldMS:           p.Canonical.HoldMS(),
		CanonicalLocalMS:          p.Canonical.LocalMS(),
		CanonicalRemoteMS:         p.Canonical.RemoteMS(),
		RemoteSharePct:            round2(p.RemoteSharePct),
		ExactRemoteSumZeroLocalMS: p.ExactRemoteSumMS,
		MovedPreRemoteMS:          p.MovedRemoteOutsideMS,
		MovedConnHoldMS:           p.MovedConn.HoldMS(),
		MovedConnLocalMS:          p.MovedConn.LocalMS(),
		MovedConnRemoteMS:         p.MovedConn.RemoteMS(),
		HoldReductionMS:           p.HoldReductionMS,
		CanonicalSegments:         p.Canonical.Segments,
		MovedPreSegments:          p.MovedPreRemote,
		MovedConnSegments:         p.MovedConn.Segments,
	}

	if err := writeJSON(filepath.Join(outDir, "reconciliation.json"), dto); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(outDir, "timeline.json"), map[string]any{"proof": dto.Proof}); err != nil {
		return err
	}
	if err := writeGroupCSV(filepath.Join(outDir, "group_curves.csv"), st); err != nil {
		return err
	}
	if err := writeArchCSV(filepath.Join(outDir, "arch_curves.csv"), st); err != nil {
		return err
	}
	if err := writeExceptionsCSV(filepath.Join(outDir, "exceptions.csv"), st); err != nil {
		return err
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func writeGroupCSV(path string, st *Study) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := []string{"group", "call", "duration_ms", "t_s", "rate_per_s",
		"little_busy", "busy_avg", "busy_max", "busy_scrape",
		"queue_avg", "queue_max", "queue_scrape"}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, g := range st.Groups {
		for _, b := range g.Curve {
			row := []string{
				g.Group, g.Call, fmt.Sprintf("%d", g.DurationMS),
				fmt.Sprintf("%.0f", b.TS), fmt.Sprintf("%.1f", b.Rate),
				fmt.Sprintf("%.4f", b.LittleBusy), fmt.Sprintf("%.4f", b.BusyAvg),
				fmt.Sprintf("%d", b.BusyMax), fmt.Sprintf("%d", b.BusyScrape),
				fmt.Sprintf("%.4f", b.QueueAvg), fmt.Sprintf("%d", b.QueueMax),
				fmt.Sprintf("%d", b.QueueScrape),
			}
			if err := w.Write(row); err != nil {
				return err
			}
		}
	}
	w.Flush()
	return w.Error()
}

func writeArchCSV(path string, st *Study) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := []string{"mode", "title", "hold_ms", "t_s", "rate_per_s",
		"little_busy", "busy_avg", "busy_max", "busy_scrape",
		"queue_avg", "queue_max", "queue_scrape"}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, a := range st.Architectures {
		for _, b := range a.Curve {
			row := []string{
				a.Mode, a.Title, fmt.Sprintf("%d", a.HoldMS),
				fmt.Sprintf("%.0f", b.TS), fmt.Sprintf("%.1f", b.Rate),
				fmt.Sprintf("%.4f", b.LittleBusy), fmt.Sprintf("%.4f", b.BusyAvg),
				fmt.Sprintf("%d", b.BusyMax), fmt.Sprintf("%d", b.BusyScrape),
				fmt.Sprintf("%.4f", b.QueueAvg), fmt.Sprintf("%d", b.QueueMax),
				fmt.Sprintf("%d", b.QueueScrape),
			}
			if err := w.Write(row); err != nil {
				return err
			}
		}
	}
	w.Flush()
	return w.Error()
}

func writeExceptionsCSV(path string, st *Study) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	if err := w.Write([]string{"group", "call", "zh", "duration_ms", "need_connections",
		"demand_pool_ratio_pct", "relative_over_pool_pct", "monitor_plateau_avg_ratio_pct",
		"monitor_peak_avg_ratio_pct", "monitor_peak_max_ratio_pct",
		"ratio_dev_vs_watermark_pp", "demand_dev_vs_watermark_pp",
		"model_monitor_gap_connections", "peak_queue_max", "reason"}); err != nil {
		return err
	}
	for _, e := range st.Exceptions {
		if err := w.Write([]string{
			e.Group, e.Call, e.Zh, fmt.Sprintf("%d", e.DurationMS),
			fmt.Sprintf("%.2f", e.NeedConnections), fmt.Sprintf("%.1f", e.DemandPoolRatioPct),
			fmt.Sprintf("%.1f", e.RelativeOverPoolPct), fmt.Sprintf("%.1f", e.MonitorPlateauAvgRatioPct),
			fmt.Sprintf("%.1f", e.MonitorPeakAvgRatioPct), fmt.Sprintf("%.1f", e.MonitorPeakMaxRatioPct),
			fmt.Sprintf("%.1f", e.RatioDevVsWatermarkPP), fmt.Sprintf("%.1f", e.DemandDevVsWatermarkPP),
			fmt.Sprintf("%.2f", e.ModelMonitorGapConnections), fmt.Sprintf("%d", e.PeakQueueMax),
			e.Reason,
		}); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}
