package cacheorder

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// CanonicalSeed 是主实验固定种子（保证产物可复现）。
const CanonicalSeed int64 = 20261203

// DefaultSweepSeeds 是多种子复制使用的种子集合。
func DefaultSweepSeeds() []int64 {
	seeds := make([]int64, 16)
	for i := range seeds {
		seeds[i] = int64(1000 + i*37)
	}
	return seeds
}

// Report 是一次完整运行的全部结构化结果。
type Report struct {
	GeneratedAt      time.Time        `json:"generated_at"`
	Tool             string           `json:"tool"`
	Parameters       ReportParameters `json:"parameters"`
	TriggerPoints    []TriggerPoint   `json:"trigger_points"`
	Groups           []GroupDef       `json:"groups"`
	Canonical        []*CellResult    `json:"canonical"`
	SerializedCheck  []*CellResult    `json:"serialized_check"`
	ReconSensitivity []*CellResult    `json:"recon_sensitivity"`
	SweepRows        []SweepRow       `json:"sweep_rows"`
	SweepStats       []SweepStats     `json:"sweep_stats"`
	Bench            []BenchRow       `json:"bench"`
	Collapse         []BenchCollapse  `json:"bench_collapse"`
}

// ReportParameters 记录题目给定与实验选定的关键参数。
type ReportParameters struct {
	ConcurrencyLevels   []int          `json:"concurrency_levels"`
	TTLMS               int64          `json:"ttl_ms"`
	TTLHuman            string         `json:"ttl_human"`
	ReconcileIntervalMS int64          `json:"reconcile_interval_ms"`
	CanonicalSeed       int64          `json:"canonical_seed"`
	SweepSeeds          []int64        `json:"sweep_seeds"`
	LatencyProfile      LatencyProfile `json:"latency_profile"`
	CacheFailProb       float64        `json:"cache_fail_prob"`
	BenchDurationMS     int64          `json:"bench_duration_ms"`
	TimeUnit            string         `json:"time_unit"`
}

// RunAll 跑主实验 + 种子复制 + 吞吐基准，并把全部产物写入 outDir。
func RunAll(outDir string, sweepSeeds []int64, benchDur time.Duration, runBench bool) (*Report, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("create out dir: %w", err)
	}
	if len(sweepSeeds) == 0 {
		sweepSeeds = DefaultSweepSeeds()
	}

	rep := &Report{
		GeneratedAt:   time.Now(),
		Tool:          "gosvc/cmd/cacheorder",
		TriggerPoints: append([]TriggerPoint(nil), TriggerPoints...),
		Groups:        append([]GroupDef(nil), Groups...),
		Parameters: ReportParameters{
			ConcurrencyLevels:   []int{10, 1000},
			TTLMS:               TTLMS,
			TTLHuman:            "60s",
			ReconcileIntervalMS: 5_000,
			CanonicalSeed:       CanonicalSeed,
			SweepSeeds:          append([]int64(nil), sweepSeeds...),
			LatencyProfile:      DefaultLatency(),
			CacheFailProb:       0.03,
			BenchDurationMS:     benchDur.Milliseconds(),
			TimeUnit:            "virtual millisecond in DES; bench uses real time with injected sleeps",
		},
	}

	// 1) 主实验：4 组 × 2 并发，固定种子，保留完整台账。
	for _, c := range []int{10, 1000} {
		for gi, g := range Groups {
			seed := CanonicalSeed + int64(c)*100 + int64(gi)*7
			cfg := CanonicalConfig(seed, c)
			res := RunCell(g, cfg)
			rep.Canonical = append(rep.Canonical, res)
		}
	}

	// 1b) 证明 1 的补救对照：把读周期与写协议全部放进同一把全局串行闸门，
	//     C=1000 下四组各跑一次；客户端可见脏读必须为 0（内部顺序窗仍可能被
	//     omniscient 台账记为片段，但任何读/对账动作都无法穿插观测）。
	for gi, g := range Groups {
		cfg := CanonicalConfig(CanonicalSeed+9000+int64(gi)*13, 1000)
		cfg.SerializeAll = true
		cfg.CacheFailProb = 0 // 隔离并发交织轴：失败残留由重试/对账轴单独体现
		cfg.IncludeLedger = false
		rep.SerializedCheck = append(rep.SerializedCheck, RunCell(g, cfg))
	}

	// 1c) 对账周期敏感性：C=1000，扫描间隔 1s/5s/10s/30s，四组各跑，
	//     量化“对账记录条数/覆盖率/占比偏差”如何随扫描粒度变化。
	for _, interval := range []int64{1000, 5000, 10000, 30000} {
		for gi, g := range Groups {
			cfg := CanonicalConfig(CanonicalSeed+7000+interval+int64(gi)*31, 1000)
			cfg.ReconInterval = interval
			cfg.ReconPhase = interval / 2
			cfg.IncludeLedger = false
			rep.ReconSensitivity = append(rep.ReconSensitivity, RunCell(g, cfg))
		}
	}

	// 2) 多种子复制：轻量配置，只留聚合行。
	for _, seed := range sweepSeeds {
		for _, c := range []int{10, 1000} {
			for gi, g := range Groups {
				cellSeed := seed*10000 + int64(c) + int64(gi)*1000
				cfg := SweepConfig(cellSeed, c)
				cfg.Seed = cellSeed
				res := RunCell(g, cfg)
				rep.SweepRows = append(rep.SweepRows, res.ToSweepRow(seed))
			}
		}
	}
	for _, g := range Groups {
		for _, c := range []int{10, 1000} {
			rep.SweepStats = append(rep.SweepStats, SummarizeSweep(rep.SweepRows, g.Code, c))
		}
	}

	// 3) 串行化吞吐基准（真实 goroutine + 注入延迟）。
	if runBench {
		rep.Bench = RunThroughputBench(benchDur)
		rep.Collapse = BenchCollapseFromRows(rep.Bench)
	}

	if err := writeResultsJSON(filepath.Join(outDir, "results.json"), rep); err != nil {
		return rep, err
	}
	if err := writeSummaryCSV(filepath.Join(outDir, "summary.csv"), rep.Canonical); err != nil {
		return rep, err
	}
	if err := writeEpisodesCSV(filepath.Join(outDir, "episodes.csv"), rep.Canonical); err != nil {
		return rep, err
	}
	if err := writeReconCSV(filepath.Join(outDir, "reconcile_records.csv"), rep.Canonical); err != nil {
		return rep, err
	}
	if err := writeStaleSamplesCSV(filepath.Join(outDir, "stale_read_samples.csv"), rep.Canonical); err != nil {
		return rep, err
	}
	if err := writeSweepCSV(filepath.Join(outDir, "replication.csv"), rep.SweepRows); err != nil {
		return rep, err
	}
	if err := writeSweepStatsCSV(filepath.Join(outDir, "sweep_stats.csv"), rep.SweepStats); err != nil {
		return rep, err
	}
	if err := writeReconSensitivityCSV(filepath.Join(outDir, "recon_sensitivity.csv"), rep.ReconSensitivity); err != nil {
		return rep, err
	}
	if runBench {
		if err := WriteBenchCSV(filepath.Join(outDir, "throughput.csv"), rep.Bench); err != nil {
			return rep, err
		}
		if err := WriteCollapseCSV(filepath.Join(outDir, "throughput_collapse.csv"), rep.Collapse); err != nil {
			return rep, err
		}
	}
	if err := writeTablesMD(filepath.Join(outDir, "tables.md"), rep); err != nil {
		return rep, err
	}
	if err := WriteChartSVG(filepath.Join(outDir, "chart.svg"), rep.Canonical); err != nil {
		return rep, err
	}
	return rep, nil
}

func writeResultsJSON(path string, rep *Report) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func writeCSV(path string, header []string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	if err := w.Write(header); err != nil {
		return err
	}
	if err := w.WriteAll(rows); err != nil {
		return err
	}
	w.Flush()
	return w.Error()
}

func f64(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
func i64(v int64) string   { return strconv.FormatInt(v, 10) }
func i(v int) string       { return strconv.Itoa(v) }

// shareMaps 计算每个并发度下四组的片段/对账占比。
func shareMaps(cells []*CellResult) (epShare, recShare map[string]float64) {
	epShare = map[string]float64{}
	recShare = map[string]float64{}
	totEp := map[int]int{}
	totRec := map[int]int{}
	for _, r := range cells {
		totEp[r.Config.Concurrency] += r.Summary.TrueEpisodes
		totRec[r.Config.Concurrency] += r.Summary.ReconRecords
	}
	for _, r := range cells {
		key := fmt.Sprintf("C%d/%s", r.Config.Concurrency, r.Group.Code)
		if totEp[r.Config.Concurrency] > 0 {
			epShare[key] = float64(r.Summary.TrueEpisodes) / float64(totEp[r.Config.Concurrency]) * 100
		}
		if totRec[r.Config.Concurrency] > 0 {
			recShare[key] = float64(r.Summary.ReconRecords) / float64(totRec[r.Config.Concurrency]) * 100
		}
	}
	return
}

func writeSummaryCSV(path string, cells []*CellResult) error {
	epShare, recShare := shareMaps(cells)
	header := []string{
		"cell", "group", "order", "practice", "trigger", "concurrency", "seed",
		"reads", "stale_reads", "stale_reads_per_1k",
		"updates", "aborted_updates", "retry_exhausted", "writer_cache_failures", "cache_op_failures",
		"true_episodes", "recon_records", "caught_episodes", "missed_episodes",
		"recon_coverage_pct", "count_dev_pct",
		"episode_share_pct_within_c", "recon_share_pct_within_c", "share_dev_pp",
		"total_exposure_ms", "mean_episode_ms", "max_episode_ms", "episodes_per_update",
	}
	rows := make([][]string, 0, len(cells))
	for _, r := range cells {
		key := fmt.Sprintf("C%d/%s", r.Config.Concurrency, r.Group.Code)
		es := epShare[key]
		rs := recShare[key]
		rows = append(rows, []string{
			r.CellID, r.Group.Code, r.Group.Order, r.Group.Practice, r.Group.Trigger,
			i(r.Config.Concurrency), i64(r.Config.Seed),
			i64(r.Summary.Reads), i64(r.Summary.StaleReads), f64(r.Summary.StaleReadRatePer1k),
			i(r.Summary.UpdatesScheduled), i(r.Summary.AbortedUpdates), i(r.Summary.RetryExhausted),
			i(r.Summary.WriterCacheFails), i64(r.Summary.CacheOpFailures),
			i(r.Summary.TrueEpisodes), i(r.Summary.ReconRecords),
			i(r.Summary.CaughtEpisodes), i(r.Summary.MissedEpisodes),
			f64(r.Summary.CoveragePct), f64(r.Summary.CountDevPct),
			f64(es), f64(rs), f64(rs - es),
			i64(r.Summary.TotalExposureMS), f64(r.Summary.MeanEpisodeMS),
			i64(r.Summary.MaxEpisodeMS), f64(r.Summary.EpisodePerUpdate),
		})
	}
	return writeCSV(path, header, rows)
}

func writeEpisodesCSV(path string, cells []*CellResult) error {
	header := []string{"cell", "group", "concurrency", "seed", "episode_id",
		"start_ms", "end_ms", "duration_ms", "cause", "cache_version", "db_version",
		"caught_by_recon", "recon_record_id"}
	var rows [][]string
	for _, r := range cells {
		for _, ep := range r.Episodes {
			rows = append(rows, []string{
				ep.Cell, ep.GroupCode, i(ep.Concurrency), i64(ep.Seed), i(ep.ID),
				i64(ep.StartMS), i64(ep.EndMS), i64(ep.DurationMS), ep.Cause,
				i64(ep.CacheVersion), i64(ep.DBVersion),
				strconv.FormatBool(ep.CaughtByRecon), i(ep.ReconRecordID),
			})
		}
	}
	return writeCSV(path, header, rows)
}

func writeReconCSV(path string, cells []*CellResult) error {
	header := []string{"record_id", "cell", "group", "concurrency", "seed", "t_ms",
		"key", "cache_version", "db_version", "action", "episode_id"}
	var rows [][]string
	for _, r := range cells {
		for _, rc := range r.Recon {
			rows = append(rows, []string{
				i(rc.ID), rc.Cell, rc.GroupCode, i(rc.Concurrency), i64(rc.Seed), i64(rc.TMS),
				rc.Key, i64(rc.CacheVersion), i64(rc.DBVersion), rc.Action, i(rc.EpisodeID),
			})
		}
	}
	return writeCSV(path, header, rows)
}

func writeStaleSamplesCSV(path string, cells []*CellResult) error {
	header := []string{"cell", "group", "concurrency", "t_ms", "reader_id", "path",
		"returned_version", "db_version"}
	var rows [][]string
	for _, r := range cells {
		for _, s := range r.StaleSamples {
			rows = append(rows, []string{
				s.Cell, s.GroupCode, i(s.Concurrency), i64(s.TMS), i(s.ReaderID), s.Path,
				i64(s.ReturnedVer), i64(s.DBVersion),
			})
		}
	}
	return writeCSV(path, header, rows)
}

func writeSweepCSV(path string, rows []SweepRow) error {
	header := []string{"seed", "group", "concurrency", "reads", "stale_reads",
		"true_episodes", "recon_records", "caught", "exposure_ms", "max_episode_ms",
		"coverage_pct", "count_dev_pct"}
	out := make([][]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, []string{
			i64(r.Seed), r.GroupCode, i(r.Concurrency), i64(r.Reads), i64(r.StaleReads),
			i(r.TrueEpisodes), i(r.ReconRecords), i(r.Caught), i64(r.ExposureMS),
			i64(r.MaxEpisodeMS), f64(r.CoveragePct), f64(r.CountDevPct),
		})
	}
	return writeCSV(path, header, out)
}

func writeSweepStatsCSV(path string, stats []SweepStats) error {
	header := []string{"group", "concurrency", "n", "ep_mean", "ep_sd", "ep_min",
		"ep_p50", "ep_p95", "ep_max", "recon_mean", "stale_reads_mean",
		"exposure_ms_mean", "coverage_pct_mean", "count_dev_pct_mean"}
	rows := make([][]string, 0, len(stats))
	for _, s := range stats {
		rows = append(rows, []string{
			s.GroupCode, i(s.Concurrency), i(s.N), f64(s.EpMean), f64(s.EpSD),
			i(s.EpMin), i(s.EpP50), i(s.EpP95), i(s.EpMax),
			f64(s.ReconMean), f64(s.StaleMean), f64(s.ExposureMean),
			f64(s.CoverageMean), f64(s.DevMean),
		})
	}
	return writeCSV(path, header, rows)
}

func writeReconSensitivityCSV(path string, cells []*CellResult) error {
	header := []string{"recon_interval_ms", "group", "concurrency", "true_episodes",
		"recon_records", "caught", "coverage_pct", "count_dev_pct", "stale_reads",
		"total_exposure_ms", "max_episode_ms", "writer_cache_failures"}
	rows := make([][]string, 0, len(cells))
	for _, r := range cells {
		rows = append(rows, []string{
			i64(r.Config.ReconInterval), r.Group.Code, i(r.Config.Concurrency),
			i(r.Summary.TrueEpisodes), i(r.Summary.ReconRecords), i(r.Summary.CaughtEpisodes),
			f64(r.Summary.CoveragePct), f64(r.Summary.CountDevPct), i64(r.Summary.StaleReads),
			i64(r.Summary.TotalExposureMS), i64(r.Summary.MaxEpisodeMS), i(r.Summary.WriterCacheFails),
		})
	}
	return writeCSV(path, header, rows)
}

// WriteBenchCSV 写出吞吐基准明细。
func WriteBenchCSV(path string, rows []BenchRow) error {
	header := []string{"workload", "workload_name", "concurrency", "mode", "ops",
		"wall_seconds", "ops_per_sec", "latency_ms", "serial_cap_ops_per_sec"}
	out := make([][]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, []string{
			r.WorkloadID, r.WorkloadName, i(r.Concurrency), r.Mode, i64(r.Ops),
			f64(r.WallSeconds), f64(r.OpsPerSec), f64(r.LatencyMS), f64(r.SerialCapOpsPerSec),
		})
	}
	return writeCSV(path, header, out)
}

// WriteCollapseCSV 写出塌缩比例汇总。
func WriteCollapseCSV(path string, rows []BenchCollapse) error {
	header := []string{"workload", "concurrency", "concurrent_ops_per_sec",
		"serialized_ops_per_sec", "serial_cap_ops_per_sec", "collapse_pct", "serial_vs_cap_pct"}
	out := make([][]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, []string{
			r.WorkloadID, i(r.Concurrency), f64(r.Concurrent), f64(r.Serialized),
			f64(r.SerialCap), f64(r.CollapsePct), f64(r.VsCapPct),
		})
	}
	return writeCSV(path, header, out)
}

// writeTablesMD 生成可直接贴进报告的 Markdown 表（数字全部来自本次运行）。
func writeTablesMD(path string, rep *Report) error {
	var b []byte
	b = append(b, "# 自动生成的结果表（由 `go run ./cmd/cacheorder sim` 写出）\n\n"...)
	b = append(b, fmt.Sprintf("- 生成时间：%s\n", rep.GeneratedAt.Format("2006-01-02 15:04:05"))...)
	b = append(b, fmt.Sprintf("- 主实验种子：%d；TTL：%dms（60s）；对账周期：%dms\n\n",
		rep.Parameters.CanonicalSeed, rep.Parameters.TTLMS, rep.Parameters.ReconcileIntervalMS)...)

	b = append(b, "## 表1 四组顺序 × 并发 10/1000：不一致条数 vs 对账记录（canonical 种子）\n\n"...)
	b = append(b, "| 组 | 顺序 | 做法/触发点 | C | 读次数 | 脏读条数 | 真实不一致片段 | 对账记录 | 对账覆盖% | 条数偏差% | 片段总暴露ms | 平均片段ms | 最大片段ms |\n"...)
	b = append(b, "|---|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n"...)
	for _, r := range rep.Canonical {
		b = append(b, fmt.Sprintf("| %s | `%s` | %s（%s） | %d | %d | %d | **%d** | **%d** | %.1f | %.1f | %d | %.2f | %d |\n",
			r.Group.Code, r.Group.Order, r.Group.Practice, r.Group.Trigger,
			r.Config.Concurrency, r.Summary.Reads, r.Summary.StaleReads,
			r.Summary.TrueEpisodes, r.Summary.ReconRecords,
			r.Summary.CoveragePct, r.Summary.CountDevPct,
			r.Summary.TotalExposureMS, r.Summary.MeanEpisodeMS, r.Summary.MaxEpisodeMS)...)
	}

	b = append(b, "\n## 表2 占比与占比偏差（同一并发度内四组占比）\n\n"...)
	epShare, recShare := shareMaps(rep.Canonical)
	b = append(b, "| C | 组 | 片段占比% | 对账占比% | 占比偏差(对账-真实, pp) |\n"...)
	b = append(b, "|---:|---|---:|---:|---:|\n"...)
	for _, r := range rep.Canonical {
		key := fmt.Sprintf("C%d/%s", r.Config.Concurrency, r.Group.Code)
		b = append(b, fmt.Sprintf("| %d | %s | %.2f | %.2f | %+.2f |\n",
			r.Config.Concurrency, r.Group.Code, epShare[key], recShare[key], recShare[key]-epShare[key])...)
	}

	b = append(b, "\n## 表3 多种子复制（16 seeds，轻量配置）均值±标准差\n\n"...)
	b = append(b, "| C | 组 | 片段均值 | 片段SD | p50 | p95 | max | 对账均值 | 脏读均值 | 暴露ms均值 | 覆盖%均值 | 条数偏差%均值 |\n"...)
	b = append(b, "|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n"...)
	for _, s := range rep.SweepStats {
		b = append(b, fmt.Sprintf("| %d | %s | %.2f | %.2f | %d | %d | %d | %.2f | %.1f | %.1f | %.1f | %.1f |\n",
			s.Concurrency, s.GroupCode, s.EpMean, s.EpSD, s.EpP50, s.EpP95, s.EpMax,
			s.ReconMean, s.StaleMean, s.ExposureMean, s.CoverageMean, s.DevMean)...)
	}

	if len(rep.ReconSensitivity) > 0 {
		b = append(b, "\n## 表4 对账周期敏感性（C=1000，固定种子族，只看聚合）\n\n"...)
		b = append(b, "| 对账周期 | 组 | 真实片段 | 对账记录 | 覆盖% | 条数偏差% | 脏读 | 暴露ms | 最大片段ms | 写路径缓存失败 |\n"...)
		b = append(b, "|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|\n"...)
		for _, r := range rep.ReconSensitivity {
			b = append(b, fmt.Sprintf("| %dms | %s | %d | %d | %.1f | %.1f | %d | %d | %d | %d |\n",
				r.Config.ReconInterval, r.Group.Code, r.Summary.TrueEpisodes, r.Summary.ReconRecords,
				r.Summary.CoveragePct, r.Summary.CountDevPct, r.Summary.StaleReads,
				r.Summary.TotalExposureMS, r.Summary.MaxEpisodeMS, r.Summary.WriterCacheFails)...)
		}
	}

	if len(rep.Bench) > 0 {
		b = append(b, "\n## 表5 串行化代价（真实 goroutine，注入延迟，每单元 1s）\n\n"...)
		b = append(b, "| 路径 | C | 模式 | ops/s | 串行理论上界 ops/s |\n"...)
		b = append(b, "|---|---:|---|---:|---:|\n"...)
		for _, r := range rep.Bench {
			mode := "并发无锁"
			if r.Mode == "serialized_global_lock" {
				mode = "全局串行锁"
			}
			b = append(b, fmt.Sprintf("| %s | %d | %s | %.0f | %.0f |\n",
				r.WorkloadName, r.Concurrency, mode, r.OpsPerSec, r.SerialCapOpsPerSec)...)
		}
		b = append(b, "\n### 塌缩比例\n\n"...)
		b = append(b, "| 路径 | C | 并发 ops/s | 串行 ops/s | 塌缩% | 串行/理论上界% |\n"...)
		b = append(b, "|---|---:|---:|---:|---:|---:|\n"...)
		for _, c := range rep.Collapse {
			b = append(b, fmt.Sprintf("| %s | %d | %.0f | %.0f | %.1f | %.1f |\n",
				c.WorkloadID, c.Concurrency, c.Concurrent, c.Serialized, c.CollapsePct, c.VsCapPct)...)
		}
	}

	if len(rep.SerializedCheck) > 0 {
		b = append(b, "\n## 表6 全局串行化对照（C=1000，失败注入关闭，验证竞争轴被消除）\n\n"...)
		b = append(b, "| 组 | 串行后脏读 | 台账片段（含协议内不可观测窗口） |\n"...)
		b = append(b, "|---|---:|---:|\n"...)
		for _, r := range rep.SerializedCheck {
			b = append(b, fmt.Sprintf("| %s | %d | %d |\n",
				r.Group.Code, r.Summary.StaleReads, r.Summary.TrueEpisodes)...)
		}
	}

	return os.WriteFile(path, b, 0o644)
}
