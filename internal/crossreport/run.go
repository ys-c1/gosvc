package crossreport

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// Check 是实验室自带的一条断言。
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// CatalogView 是 catalog.json 的结构。
type CatalogView struct {
	Title              string      `json:"title"`
	Seed               uint64      `json:"seed"`
	SlowThresholdMS    int         `json:"slow_threshold_ms"`
	ReportDeadlineMS   int         `json:"report_deadline_ms"`
	AggOverheadMS      int         `json:"agg_overhead_ms"`
	GroupKs            []int       `json:"group_ks"`
	Dbs                []DB        `json:"dbs"`
	Groups             []GroupView `json:"groups"`
	Reports            []Report    `json:"reports"`
	AggSet             []string    `json:"agg_set"`
	AggSetSize         int         `json:"agg_set_size"`
	CrossDBReportCount int         `json:"cross_db_report_count"`
}

// GroupView 描述一个库数组别。
type GroupView struct {
	K      int      `json:"k"`
	Label  string   `json:"label"`
	Roster []DBID   `json:"roster"`
	Names  []string `json:"roster_names"`
}

// TimeoutEvent 统一超时事件（四组矩阵超时 + 真实截止实验 + 池满压力）。
type TimeoutEvent struct {
	Kind       string      `json:"kind"` // matrix-classified|deadline-enforced|pool-stress
	StressName string      `json:"stress_name,omitempty"`
	Cell       *CellResult `json:"cell"`
}

// Bundle 是一次实验室运行的全部产物。
type Bundle struct {
	Meta             map[string]any     `json:"meta"`
	Catalog          CatalogView        `json:"catalog"`
	RecordCount      int                `json:"record_count"`
	MatrixCells      []CellResult       `json:"matrix_cells"`
	AggCells         []CellResult       `json:"agg_cells"`
	GomaxprocsSweep  []SweepRow         `json:"gomaxprocs_sweep"`
	ConcurrencySweep []SweepRow         `json:"concurrency_sweep"`
	ConcurrencyBatch map[string]float64 `json:"concurrency_batch_wall_ms"`
	Stress           []*StressResult    `json:"stress"`
	DeadlineDemo     []CellResult       `json:"deadline_demo"`
	TimeoutEvents    []TimeoutEvent     `json:"timeout_events"`
	Checks           []Check            `json:"checks"`
	Outputs          map[string]string  `json:"outputs,omitempty"`
}

// Run 执行完整证据实验室并把全部产物写到 outDir，返回 Bundle。
func Run(outDir string) (*Bundle, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	lab := NewLab()
	reports := lab.Reports
	ds := lab.DS
	ctx := context.Background()

	b := &Bundle{
		Meta: map[string]any{
			"tool":        "cmd/crosslab",
			"module":      "gosvc/internal/crossreport",
			"go":          runtimeVersion(),
			"cpus":        max(1, runtimeNumCPU()),
			"description": "跨库报表串行求和/并行取最慢/聚合层集合 S 四组库数对账",
		},
		RecordCount: len(ds.Records),
	}

	// ---------- 1. 目录与慢查询日志 ----------
	cv := CatalogView{
		Title:            "跨库报表证据目录：五库 / 四组库数 K=2,3,4,5 / 八张报表",
		Seed:             Seed,
		SlowThresholdMS:  SlowThresholdMS,
		ReportDeadlineMS: ReportDeadlineMS,
		AggOverheadMS:    AggOverheadMS,
		GroupKs:          GroupKs,
		Dbs:              DBCatalog,
		Reports:          reports,
		AggSet:           AggSetIDs(reports),
		AggSetSize:       len(AggregationSet(reports)),
		CrossDBReportCount: func() int {
			n := 0
			for _, r := range reports {
				if r.CrossDB() {
					n++
				}
			}
			return n
		}(),
	}
	for _, k := range GroupKs {
		roster := Roster(k)
		names := make([]string, len(roster))
		for i, id := range roster {
			names[i] = DBName(id)
		}
		cv.Groups = append(cv.Groups, GroupView{K: k, Label: GroupLabel(k), Roster: roster, Names: names})
	}
	b.Catalog = cv

	if err := writeJSON(filepath.Join(outDir, "catalog.json"), cv); err != nil {
		return nil, err
	}
	if err := writeJSONL(filepath.Join(outDir, "slow-query.jsonl"), ds.Records); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(outDir, "slow-query.log"), []byte(RenderSlowLog(ds.Records)), 0o644); err != nil {
		return nil, err
	}

	// ---------- 2. 四组 K × 8 报表 × 串行/并行 = 64 个矩阵格子（真实墙钟） ----------
	runner := NewRunner(RealSleeper{}, lab.Ev, DefaultPoolCap, AggPoolCap)
	for _, k := range GroupKs {
		for _, rep := range reports {
			recs := ds.RecordsForCell(k, rep.ID)
			serial := runner.RunCell(ctx, recs, rep, ModeSerial, CellOpts{
				Experiment: "matrix", DeadlineMS: ReportDeadlineMS, ResetMeter: true,
			})
			b.MatrixCells = append(b.MatrixCells, *serial)
			parallel := runner.RunCell(ctx, recs, rep, ModeParallel, CellOpts{
				Experiment: "matrix", DeadlineMS: ReportDeadlineMS, ResetMeter: true,
			})
			b.MatrixCells = append(b.MatrixCells, *parallel)
		}
	}

	// ---------- 3. 聚合层：S 中 5 张报表各按其语义库宽执行一次 ----------
	for _, rep := range AggregationSet(reports) {
		sk := rep.SemanticGroupK
		recs := ds.RecordsForCell(sk, rep.ID)
		c := runner.RunCell(ctx, recs, rep, ModeAgg, CellOpts{
			Experiment: "agg", DeadlineMS: ReportDeadlineMS, ResetMeter: true,
		})
		c.Phase = "agg"
		b.AggCells = append(b.AggCells, *c)
	}

	// ---------- 4. 真实截止时间实验：所有矩阵判超时的串行格子强制 1500ms 截止 ----------
	for i := range b.MatrixCells {
		c := &b.MatrixCells[i]
		if c.Mode != ModeSerial || !c.TimedOut {
			continue
		}
		rep, _ := ReportByID(reports, c.ReportID)
		recs := ds.RecordsForCell(c.GroupK, c.ReportID)
		demo := runner.RunCell(ctx, recs, rep, ModeSerial, CellOpts{
			Experiment: "deadline-demo", DeadlineMS: ReportDeadlineMS, Enforce: true, ResetMeter: true,
		})
		demo.Phase = "deadline"
		b.DeadlineDemo = append(b.DeadlineDemo, *demo)
		b.TimeoutEvents = append(b.TimeoutEvents, TimeoutEvent{Kind: "deadline-enforced", Cell: demo})
	}
	for i := range b.MatrixCells {
		c := b.MatrixCells[i]
		if c.TimedOut {
			cp := c
			b.TimeoutEvents = append(b.TimeoutEvents, TimeoutEvent{Kind: "matrix-classified", Cell: &cp})
		}
	}

	// ---------- 5. 并行度扫描 A：GOMAXPROCS=1/2/16 下跑 S 的 5 个语义串行格子 ----------
	semanticCells := []struct {
		K int
		R Report
	}{}
	for _, rep := range AggregationSet(reports) {
		semanticCells = append(semanticCells, struct {
			K int
			R Report
		}{rep.SemanticGroupK, rep})
	}
	for _, p := range []int{1, 2, 16} {
		prev := runtime.GOMAXPROCS(p)
		sr := NewRunner(RealSleeper{}, lab.Ev, DefaultPoolCap, AggPoolCap)
		for _, sc := range semanticCells {
			recs := ds.RecordsForCell(sc.K, sc.R.ID)
			row := sr.RunCell(ctx, recs, sc.R, ModeSerial, CellOpts{
				Experiment: fmt.Sprintf("gomaxprocs-%d", p), ResetMeter: true,
			})
			b.GomaxprocsSweep = append(b.GomaxprocsSweep, SweepRow{
				Setting:     fmt.Sprintf("GOMAXPROCS=%d", p),
				Kind:        "gomaxprocs",
				GroupK:      sc.K,
				ReportID:    sc.R.ID,
				Mode:        ModeSerial,
				BasisMS:     row.BasisMS,
				MeasuredMS:  row.MeasuredMS,
				DeltaMS:     row.MeasuredMS - row.BasisMS,
				RelDeltaPct: (row.MeasuredMS - row.BasisMS) / row.BasisMS * 100,
				PeakConns:   row.PeakConnsTotal,
			})
		}
		runtime.GOMAXPROCS(prev)
	}

	// ---------- 6. 并行度扫描 B：K=5 的 8 张报表串行批次，请求并发 C=1/4/8 ----------
	b.ConcurrencyBatch = map[string]float64{}
	for _, c := range []int{1, 4, 8} {
		rows, wall := runSerialBatch(lab, 5, c, fmt.Sprintf("concurrency-c%d", c))
		b.ConcurrencyBatch[fmt.Sprintf("C=%d_wall_ms", c)] = wall
		for _, row := range rows {
			b.ConcurrencySweep = append(b.ConcurrencySweep, SweepRow{
				Setting:     fmt.Sprintf("concurrency=%d", c),
				Kind:        "concurrency",
				GroupK:      5,
				ReportID:    row.ReportID,
				Mode:        ModeSerial,
				BasisMS:     row.BasisMS,
				MeasuredMS:  row.MeasuredMS,
				DeltaMS:     row.MeasuredMS - row.BasisMS,
				RelDeltaPct: (row.MeasuredMS - row.BasisMS) / row.BasisMS * 100,
				PeakConns:   row.PeakConnsTotal,
			})
		}
	}

	// ---------- 7. 连接占用压力实验 ----------
	stressCfgs := []StressConfig{
		{
			Name: "serial-c8-cap16", K: 5, ReportID: "R08", Concurrency: 8,
			PoolCapPerDB: 16, Mode: ModeSerial,
			Description: "现状串行循环 × 8 个并发报表请求，每库池 16（充足）",
		},
		{
			Name: "parallel-c8-cap16", K: 5, ReportID: "R08", Concurrency: 8,
			PoolCapPerDB: 16, Mode: ModeParallel,
			Description: "并行下发 × 8 并发，每库池 16（充足）：连接峰值应为 8×5=40",
		},
		{
			Name: "parallel-c8-cap2-dl1600", K: 5, ReportID: "R08", Concurrency: 8,
			PoolCapPerDB: 2, DeadlineMS: 1600, Enforce: true, Mode: ModeParallel,
			Description: "并行 × 8 并发但每库池仅 2、截止 1600ms：连接放大触发排队与超时",
		},
	}
	for _, cfg := range stressCfgs {
		sr := lab.RunStress(cfg)
		b.Stress = append(b.Stress, sr)
		for i := range sr.Cells {
			c := sr.Cells[i]
			if c.DeadlineErr || c.TimedOut {
				cp := c
				b.TimeoutEvents = append(b.TimeoutEvents, TimeoutEvent{
					Kind: "pool-stress", StressName: cfg.Name, Cell: &cp,
				})
			}
		}
	}

	// ---------- 8. 落盘 JSONL / 事件 / Markdown ----------
	if err := writeJSONL(filepath.Join(outDir, "results.jsonl"), b.MatrixCells); err != nil {
		return nil, err
	}
	if err := writeJSONL(filepath.Join(outDir, "agg-results.jsonl"), b.AggCells); err != nil {
		return nil, err
	}
	if err := writeJSONL(filepath.Join(outDir, "timeout-events.jsonl"), b.TimeoutEvents); err != nil {
		return nil, err
	}
	if err := lab.Ev.WriteJSONL(filepath.Join(outDir, "connection-events.jsonl")); err != nil {
		return nil, err
	}
	md := RenderMarkdown(b)
	b.Outputs = map[string]string{}
	for name, content := range md {
		p := filepath.Join(outDir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return nil, err
		}
		b.Outputs[name] = p
	}

	// ---------- 9. 实验室断言 ----------
	b.Checks = runChecks(b)
	if err := writeJSON(filepath.Join(outDir, "matrix.json"), b); err != nil {
		return nil, err
	}
	if err := writeJSON(filepath.Join(outDir, "checks.json"), b.Checks); err != nil {
		return nil, err
	}
	return b, nil
}

// runSerialBatch 以 C 个 worker 并发跑 K=5 的全部 8 张报表串行格子。
func runSerialBatch(lab *Lab, k, c int, exp string) ([]CellResult, float64) {
	ds := lab.DS
	rn := NewRunner(RealSleeper{}, lab.Ev, DefaultPoolCap, AggPoolCap)
	jobs := lab.Reports
	sem := make(chan struct{}, c)
	var wg sync.WaitGroup
	var mu sync.Mutex
	rows := make([]CellResult, 0, len(jobs))
	t0 := nowMs()
	for _, rep := range jobs {
		wg.Add(1)
		go func(rep Report) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			recs := ds.RecordsForCell(k, rep.ID)
			row := rn.RunCell(context.Background(), recs, rep, ModeSerial, CellOpts{
				Experiment: exp, ResetMeter: false,
			})
			mu.Lock()
			rows = append(rows, *row)
			mu.Unlock()
		}(rep)
	}
	wg.Wait()
	wall := nowMs() - t0
	// 按报表 ID 排序，输出稳定。
	sortCellsByReport(rows)
	return rows, wall
}

func sortCellsByReport(rows []CellResult) {
	// 简单插入排序（8 行），避免再引 sort 之外的包；sort 已在别处使用。
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && rows[j-1].ReportID > rows[j].ReportID; j-- {
			rows[j-1], rows[j] = rows[j], rows[j-1]
		}
	}
}

func writeJSON(path string, v any) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeJSONL(path string, items any) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	switch vs := items.(type) {
	case []BranchRecord:
		for _, v := range vs {
			if err := enc.Encode(v); err != nil {
				return err
			}
		}
	case []CellResult:
		for _, v := range vs {
			if err := enc.Encode(v); err != nil {
				return err
			}
		}
	case []TimeoutEvent:
		for _, v := range vs {
			if err := enc.Encode(v); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("writeJSONL: unsupported type %T", items)
	}
	return nil
}

func runtimeVersion() string { return runtimeVersionImpl() }
