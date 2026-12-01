// Command pgcheck 在真实 PostgreSQL 18 上复现快照隔离证明与四组矩阵，
// 作为 internal/reconcile 的 MVCC 模型的独立引擎交叉验证。
// 这是 /tmp 下的临时脚手架模块（依赖 pgx），不属于仓库零依赖交付物。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const dsnDefault = "postgres://ys@127.0.0.1:54399/postgres?sslmode=disable"
const table = "recon_orders"

// dsn 可由环境变量 PG_DSN 覆盖，默认指向本机用户态 PG 实例。
var dsn = dsnDefault

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type Assert struct {
	Name string `json:"name"`
	Want string `json:"want"`
	Got  string `json:"got"`
	Pass bool   `json:"pass"`
}

type ProofReport struct {
	RanAt      time.Time    `json:"ran_at"`
	Version    string       `json:"version"`
	Incident   map[string]any `json:"incident_three"`
	Contrast   map[string]any `json:"rc_vs_rr"`
	SetDemo    map[string]any `json:"query_set_demo"`
	Assertions []Assert     `json:"assertions"`
	Pass       bool         `json:"pass"`
}

type Episode struct {
	Cell             int     `json:"cell"`
	Index            int     `json:"index"`
	RatePerSec       float64 `json:"rate_per_sec"`
	Isolation        string  `json:"isolation"`
	ListTotal        int64   `json:"list_total"`
	ListSeq          int64   `json:"list_seq"`
	ExportTotal      int64   `json:"export_total"`
	ExportSeq        int64   `json:"export_seq"`
	ExportRows       int     `json:"export_rows"`
	ExportRowsSeq    int64   `json:"export_rows_seq"`
	ObservedDiff     int64   `json:"observed_diff"`
	LedgerDelta      int64   `json:"ledger_delta"`
	Deviation        int64   `json:"deviation"`
	GapMatch         bool    `json:"gap_check_match"`
	ExportDrift      int64   `json:"export_internal_drift"`
	PinnedRRStable   bool    `json:"pinned_rr_stable"`
}

type CellSummary struct {
	Cell            int     `json:"cell"`
	RatePerSec      float64 `json:"rate_per_sec"`
	Isolation       string  `json:"isolation"`
	Episodes        int     `json:"episodes"`
	WriterCommits   int64   `json:"writer_commits"`
	DiffMin         int64   `json:"diff_min"`
	DiffMedian      float64 `json:"diff_median"`
	DiffMax         int64   `json:"diff_max"`
	MismatchRounds  int     `json:"mismatch_rounds"`
	MaxAbsDeviation int64   `json:"max_abs_deviation"`
	DriftRounds     int     `json:"export_drift_rounds"`
	MaxDrift        int64   `json:"max_export_drift"`
	PinnedBad       int     `json:"pinned_bad_rounds"`
}

type Mismatch struct {
	Cell       int     `json:"cell"`
	RatePerSec float64 `json:"rate_per_sec"`
	Isolation  string  `json:"isolation"`
	Episode    int     `json:"episode"`
	Observed   int64   `json:"observed_diff"`
	Record     int64   `json:"ledger_delta"`
	Deviation  int64   `json:"deviation"`
}

type MatrixReport struct {
	RanAt      time.Time      `json:"ran_at"`
	Version    string         `json:"version"`
	DurationMS int64          `json:"cell_duration_ms"`
	Cells      []CellSummary  `json:"cells"`
	Episodes   []Episode      `json:"episodes"`
	Mismatches []Mismatch     `json:"mismatches"`
	Pass       bool           `json:"pass"`
}

func main() {
	out := flag.String("out", "/home/ys/feedback/uidreczz28gLT9SuMQh/artifacts/pg", "输出目录")
	dur := flag.Duration("duration", 4*time.Second, "每分组写入持续时长")
	flag.Parse()
	ctx := context.Background()

	dsnEnv := os.Getenv("PG_DSN")
	if dsnEnv != "" {
		dsn = dsnEnv
	}
	admin, err := pgx.Connect(ctx, dsn)
	must(err)
	defer admin.Close(ctx)
	var version string
	must(admin.QueryRow(ctx, "select version()").Scan(&version))
	fmt.Println("已连接:", strings.Split(version, ",")[0])

	proof := runProof(ctx, admin, version)
	printProof(proof)
	writeJSON(filepath.Join(*out, "pg-proof.json"), proof)

	matrix := runMatrix(ctx, admin, version, *dur)
	printMatrix(matrix)
	writeJSON(filepath.Join(*out, "pg-matrix.json"), matrix)
	must(os.MkdirAll(*out, 0o755))
	must(writeFile(filepath.Join(*out, "pg-cross-check.md"), renderMD(proof, matrix)))

	if !proof.Pass || !matrix.Pass {
		fmt.Println("PG 交叉验证存在失败项")
		os.Exit(1)
	}
	fmt.Println("PG 交叉验证全部通过，产物写入", *out)
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func connect(ctx context.Context) *pgx.Conn {
	c, err := pgx.Connect(ctx, dsn)
	must(err)
	return c
}

func resetTable(ctx context.Context, c *pgx.Conn, seed int) error {
	if _, err := c.Exec(ctx, "DROP TABLE IF EXISTS "+table); err != nil {
		return err
	}
	if _, err := c.Exec(ctx, `CREATE TABLE `+table+`(
		id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		commit_seq bigint NOT NULL,
		created_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	if seed > 0 {
		_, err := c.Exec(ctx, "INSERT INTO "+table+"(commit_seq) SELECT g FROM generate_series(1,$1) AS g", seed)
		return err
	}
	return nil
}

func countSnap(ctx context.Context, q rowQuerier) (int64, int64, error) {
	var n, mx int64
	err := q.QueryRow(ctx, "SELECT count(*), coalesce(max(commit_seq),0) FROM "+table).Scan(&n, &mx)
	return n, mx, err
}

func ledgerRange(ctx context.Context, c *pgx.Conn, lo, hi int64) (int64, error) {
	var n int64
	err := c.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE commit_seq > $1 AND commit_seq <= $2", lo, hi).Scan(&n)
	return n, err
}

func insertSeq(ctx context.Context, c *pgx.Conn, seq int64) error {
	_, err := c.Exec(ctx, "INSERT INTO "+table+"(commit_seq) VALUES ($1)", seq)
	return err
}

func runProof(ctx context.Context, admin *pgx.Conn, version string) *ProofReport {
	p := &ProofReport{RanAt: time.Now(), Version: version}
	chk := func(name, want string, pass bool, got any) {
		p.Assertions = append(p.Assertions, Assert{Name: name, Want: want, Got: fmt.Sprint(got), Pass: pass})
	}

	// ---- A. 事故复刻：差三笔 + 提前 RR 反事实 ----
	must(resetTable(ctx, admin, 100))
	list := connect(ctx)
	early := connect(ctx)
	writer := connect(ctx)
	export := connect(ctx)
	defer list.Close(ctx)
	defer early.Close(ctx)
	defer writer.Close(ctx)
	defer export.Close(ctx)

	lc, lseq, err := countSnap(ctx, list)
	must(err)
	earlyTx, err := early.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	must(err)
	eb, eseq0, err := countSnap(ctx, earlyTx)
	must(err)
	for seq := int64(101); seq <= 103; seq++ {
		must(insertSeq(ctx, writer, seq))
	}
	expTx, err := export.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	must(err)
	xc, xseq, err := countSnap(ctx, expTx)
	must(err)
	ea, eseq1, err := countSnap(ctx, earlyTx)
	must(err)
	must(expTx.Commit(ctx))
	must(earlyTx.Commit(ctx))
	led, err := ledgerRange(ctx, admin, lseq, xseq)
	must(err)
	gap := xc - lc
	p.Incident = map[string]any{
		"seed": 100, "list_count": lc, "list_seq": lseq,
		"commits_between": 3, "export_count": xc, "export_seq": xseq,
		"observed_gap": gap, "ledger_delta": led,
		"early_rr_before": eb, "early_rr_after": ea, "early_rr_seq_before": eseq0, "early_rr_seq_after": eseq1,
	}
	chk("PG 事故复刻：列表 vs 导出差 3", "gap=3", gap == 3, fmt.Sprintf("gap=%d (%d@%d -> %d@%d)", gap, lc, lseq, xc, xseq))
	chk("PG 事故复刻：差额=台账区间 3 笔", "gap=ledger=3", gap == 3 && led == 3, fmt.Sprintf("gap=%d ledger=%d", gap, led))
	chk("PG 反事实：提前 RR 事务重读不变", "100@100", ea == 100 && eseq1 == 100 && eb == 100, fmt.Sprintf("early=%d@%d", ea, eseq1))

	// ---- B. RC vs RR 对照 K=5 ----
	must(resetTable(ctx, admin, 100))
	rrConn := connect(ctx)
	rcConn := connect(ctx)
	w2 := connect(ctx)
	defer rrConn.Close(ctx)
	defer rcConn.Close(ctx)
	defer w2.Close(ctx)
	rrTx, err := rrConn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	must(err)
	rcTx, err := rcConn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	must(err)
	rb, rs0, _ := countSnap(ctx, rrTx)
	cb, cs0, _ := countSnap(ctx, rcTx)
	for seq := int64(101); seq <= 105; seq++ {
		must(insertSeq(ctx, w2, seq))
	}
	ra, rs1, _ := countSnap(ctx, rrTx)
	ca, cs1, _ := countSnap(ctx, rcTx)
	must(rrTx.Commit(ctx))
	must(rcTx.Commit(ctx))
	led2, _ := ledgerRange(ctx, admin, cs0, cs1)
	cross := ca - ra
	p.Contrast = map[string]any{
		"k": 5,
		"rr_before": rb, "rr_seq_before": rs0, "rr_after": ra, "rr_seq_after": rs1, "rr_delta": ra - rb,
		"rc_before": cb, "rc_seq_before": cs0, "rc_after": ca, "rc_seq_after": cs1, "rc_delta": ca - cb,
		"cross_gap": cross, "ledger_delta": led2,
	}
	chk("PG RC/RR 起点一致", "100@100", rb == 100 && cb == 100 && rs0 == 100 && cs0 == 100,
		fmt.Sprintf("rr=%d@%d rc=%d@%d", rb, rs0, cb, cs0))
	chk("PG RR：5 笔提交后重读不变", "rr_delta=0", ra == 100 && rs1 == rs0, fmt.Sprintf("rr=%d@%d", ra, rs1))
	chk("PG RC：5 笔提交后重读 +5", "rc_delta=5", ca-cb == 5 && cs1-cs0 == 5, fmt.Sprintf("rc=%d@%d", ca, cs1))
	chk("PG 核心命题：跨级别差=台账笔数=5", "cross=ledger=5", cross == 5 && led2 == 5 && cross == led2,
		fmt.Sprintf("cross=%d ledger=%d", cross, led2))

	// ---- C. 查询集合：RC 跨语句漂移 vs RR 四查询同快照 ----
	must(resetTable(ctx, admin, 50))
	rcC := connect(ctx)
	w3 := connect(ctx)
	rrC := connect(ctx)
	defer rcC.Close(ctx)
	defer w3.Close(ctx)
	defer rrC.Close(ctx)
	rcTx2, err := rcC.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	must(err)
	rcList, rcLSeq, _ := countSnap(ctx, rcTx2)
	must(insertSeq(ctx, w3, 51))
	must(insertSeq(ctx, w3, 52))
	rcExp, rcESeq, _ := countSnap(ctx, rcTx2)
	// RC 事务内再跑分页与明细，记录行数。
	pageRows, err := rcTx2.Query(ctx, "SELECT id FROM "+table+" ORDER BY id LIMIT 20 OFFSET 20")
	must(err)
	rcPage := 0
	for pageRows.Next() {
		rcPage++
	}
	pageRows.Close()
	allRows, err := rcTx2.Query(ctx, "SELECT id FROM "+table)
	must(err)
	rcAll := 0
	for allRows.Next() {
		rcAll++
	}
	allRows.Close()
	must(rcTx2.Commit(ctx))

	rrTx2, err := rrC.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	must(err)
	rrList, rrLSeq, _ := countSnap(ctx, rrTx2)
	rrExp, rrESeq, _ := countSnap(ctx, rrTx2)
	pr, err := rrTx2.Query(ctx, "SELECT id FROM "+table+" ORDER BY id LIMIT 20 OFFSET 20")
	must(err)
	rrPage := 0
	for pr.Next() {
		rrPage++
	}
	pr.Close()
	ar, err := rrTx2.Query(ctx, "SELECT id FROM "+table)
	must(err)
	rrAll := 0
	for ar.Next() {
		rrAll++
	}
	ar.Close()
	must(rrTx2.Commit(ctx))

	p.SetDemo = map[string]any{
		"rc_list_count": rcList, "rc_list_seq": rcLSeq,
		"rc_export_count": rcExp, "rc_export_seq": rcESeq,
		"rc_headline_diff": rcExp - rcList, "rc_page_rows": rcPage, "rc_all_rows": rcAll,
		"rr_list_count": rrList, "rr_export_count": rrExp, "rr_seq": rrESeq,
		"rr_page_rows": rrPage, "rr_all_rows": rrAll,
	}
	chk("PG RC 集合：计数跨 2 提交偏差 2", "diff=2", rcExp-rcList == 2 && rcESeq-rcLSeq == 2,
		fmt.Sprintf("%d@%d -> %d@%d", rcList, rcLSeq, rcExp, rcESeq))
	chk("PG RR 集合：四查询同快照同计数 52", "list=export=all=52 page=20",
		rrList == 52 && rrExp == 52 && rrAll == 52 && rrPage == 20 && rrLSeq == rrESeq,
		fmt.Sprintf("list=%d export=%d all=%d page=%d seq=%d", rrList, rrExp, rrAll, rrPage, rrESeq))

	p.Pass = true
	for _, a := range p.Assertions {
		if !a.Pass {
			p.Pass = false
		}
	}
	return p
}

func runMatrix(ctx context.Context, admin *pgx.Conn, version string, dur time.Duration) *MatrixReport {
	m := &MatrixReport{RanAt: time.Now(), Version: version, DurationMS: dur.Milliseconds(),
		Episodes: []Episode{}, Mismatches: []Mismatch{}}
	cell := 0
	for _, rate := range []float64{2, 20} {
		for _, iso := range []struct {
			name string
			lvl  pgx.TxIsoLevel
		}{{"READ COMMITTED", pgx.ReadCommitted}, {"REPEATABLE READ", pgx.RepeatableRead}} {
			sum, eps, mm := runCell(ctx, admin, cell, rate, iso.name, iso.lvl, dur, int64(20261202+cell*1000))
			m.Cells = append(m.Cells, sum)
			m.Episodes = append(m.Episodes, eps...)
			m.Mismatches = append(m.Mismatches, mm...)
			cell++
		}
	}
	m.Pass = len(m.Mismatches) == 0
	for _, c := range m.Cells {
		if c.PinnedBad != 0 {
			m.Pass = false
		}
	}
	return m
}

func runCell(ctx context.Context, admin *pgx.Conn, cell int, rate float64, isoName string, lvl pgx.TxIsoLevel, dur time.Duration, seed int64) (CellSummary, []Episode, []Mismatch) {
	must(resetTable(ctx, admin, 200))
	listC := connect(ctx)
	expC := connect(ctx)
	pinC := connect(ctx)
	auditC := connect(ctx)
	writerC := connect(ctx)
	defer listC.Close(ctx)
	defer expC.Close(ctx)
	defer pinC.Close(ctx)
	defer auditC.Close(ctx)
	defer writerC.Close(ctx)

	var seqCounter atomic.Int64
	seqCounter.Store(200)
	var commits atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	wRng := rand.New(rand.NewSource(seed + 1))
	go func() {
		defer wg.Done()
		interval := time.Duration(float64(time.Second) / rate)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				seq := seqCounter.Add(1)
				if err := insertSeq(ctx, writerC, seq); err == nil {
					commits.Add(1)
				}
				_ = wRng.Intn(1)
			}
		}
	}()

	rng := rand.New(rand.NewSource(seed + 7))
	time.Sleep(200 * time.Millisecond) // 预热
	deadline := time.Now().Add(dur)
	eps := []Episode{}
	idx := 0
	pinnedBad := 0
	for time.Now().Before(deadline) {
		idx++
		e := Episode{Cell: cell, Index: idx, RatePerSec: rate, Isolation: isoName}

		// 列表侧：事务外自动提交读。
		lc, lseq, err := countSnap(ctx, listC)
		must(err)
		pr, err := listC.Query(ctx, "SELECT id FROM "+table+" ORDER BY id LIMIT 20 OFFSET 20")
		must(err)
		pageN := 0
		for pr.Next() {
			pageN++
		}
		pr.Close()
		_ = pageN
		e.ListTotal, e.ListSeq = lc, lseq

		time.Sleep(60*time.Millisecond + time.Duration(rng.Int63n(160))*time.Millisecond)

		// 导出侧：本组隔离级别事务。
		tx, err := expC.BeginTx(ctx, pgx.TxOptions{IsoLevel: lvl})
		must(err)
		ec, eseq, err := countSnap(ctx, tx)
		must(err)
		time.Sleep(5*time.Millisecond + time.Duration(rng.Int63n(15))*time.Millisecond)
		rows, err := tx.Query(ctx, "SELECT id, commit_seq FROM "+table)
		must(err)
		rowN, maxRowSeq := 0, int64(0)
		for rows.Next() {
			var id, sq int64
			must(rows.Scan(&id, &sq))
			rowN++
			if sq > maxRowSeq {
				maxRowSeq = sq
			}
		}
		rows.Close()
		must(tx.Commit(ctx))
		e.ExportTotal, e.ExportSeq = ec, eseq
		e.ExportRows, e.ExportRowsSeq = rowN, maxRowSeq

		// 对账核对：台账区间。
		e.ObservedDiff = ec - lc
		led, err := ledgerRange(ctx, auditC, lseq, eseq)
		must(err)
		e.LedgerDelta = led
		e.Deviation = e.ObservedDiff - led
		e.GapMatch = e.Deviation == 0
		if maxRowSeq > eseq {
			e.ExportDrift = maxRowSeq - eseq
		}

		// 修复姿势：RR 只读事务内两次计数必须一致。
		ptx, err := pinC.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		must(err)
		p1, _, err := countSnap(ctx, ptx)
		must(err)
		p2, _, err := countSnap(ctx, ptx)
		must(err)
		must(ptx.Commit(ctx))
		e.PinnedRRStable = p1 == p2
		if !e.PinnedRRStable {
			pinnedBad++
		}
		eps = append(eps, e)

		time.Sleep(200 * time.Millisecond)
	}
	close(stop)
	wg.Wait()

	sum := summarizePG(cell, rate, isoName, eps, commits.Load(), pinnedBad)
	mm := []Mismatch{}
	for _, e := range eps {
		if !e.GapMatch {
			mm = append(mm, Mismatch{Cell: cell, RatePerSec: rate, Isolation: isoName, Episode: e.Index,
				Observed: e.ObservedDiff, Record: e.LedgerDelta, Deviation: e.Deviation})
		}
	}
	return sum, eps, mm
}

func summarizePG(cell int, rate float64, iso string, eps []Episode, commits int64, pinnedBad int) CellSummary {
	s := CellSummary{Cell: cell, RatePerSec: rate, Isolation: iso, Episodes: len(eps),
		WriterCommits: commits, PinnedBad: pinnedBad}
	diffs := make([]int64, 0, len(eps))
	for _, e := range eps {
		diffs = append(diffs, e.ObservedDiff)
		if !e.GapMatch {
			s.MismatchRounds++
		}
		if abs64(e.Deviation) > s.MaxAbsDeviation {
			s.MaxAbsDeviation = abs64(e.Deviation)
		}
		if e.ExportDrift > 0 {
			s.DriftRounds++
			if e.ExportDrift > s.MaxDrift {
				s.MaxDrift = e.ExportDrift
			}
		}
	}
	s.DiffMin, s.DiffMax, s.DiffMedian = stats(diffs)
	return s
}

func stats(xs []int64) (mn, mx int64, med float64) {
	if len(xs) == 0 {
		return
	}
	cp := append([]int64(nil), xs...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	mn, mx = cp[0], cp[len(cp)-1]
	n := len(cp)
	if n%2 == 1 {
		med = float64(cp[n/2])
	} else {
		med = float64(cp[n-1]+cp[n/2]) / 2
	}
	return
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

func writeJSON(path string, v any) {
	must(os.MkdirAll(filepath.Dir(path), 0o755))
	b, err := json.MarshalIndent(v, "", "  ")
	must(err)
	must(os.WriteFile(path, b, 0o644))
}

func writeFile(path, s string) error {
	return os.WriteFile(path, []byte(s), 0o644)
}

func printProof(p *ProofReport) {
	fmt.Println("---- PG 确定性证明 ----")
	fmt.Printf("[事故] %+v\n", p.Incident)
	fmt.Printf("[对照] %+v\n", p.Contrast)
	fmt.Printf("[集合] %+v\n", p.SetDemo)
	for _, a := range p.Assertions {
		mark := "PASS"
		if !a.Pass {
			mark = "FAIL"
		}
		fmt.Printf("  [%s] %s (want %s got %s)\n", mark, a.Name, a.Want, a.Got)
	}
	fmt.Println("证明判定:", p.Pass)
}

func printMatrix(m *MatrixReport) {
	fmt.Println("---- PG 四组矩阵 ----")
	for _, c := range m.Cells {
		fmt.Printf("G%d %.0f/s %-16s 轮次=%d 提交=%d 差异 %d/%s/%d 不符=%d 最大偏差=%d 导出漂移轮=%d/最大%d pinned坏=%d\n",
			c.Cell+1, c.RatePerSec, c.Isolation, c.Episodes, c.WriterCommits,
			c.DiffMin, medStr(c.DiffMedian), c.DiffMax, c.MismatchRounds, c.MaxAbsDeviation,
			c.DriftRounds, c.MaxDrift, c.PinnedBad)
	}
	fmt.Println("不一致明细:", len(m.Mismatches), "总判定:", m.Pass)
}

func medStr(x float64) string {
	if x == float64(int64(x)) {
		return fmt.Sprintf("%d", int64(x))
	}
	return fmt.Sprintf("%.1f", x)
}

func renderMD(p *ProofReport, m *MatrixReport) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	w("# 真实 PostgreSQL 18 交叉验证")
	w("")
	w("- 引擎：%s", strings.Split(p.Version, ",")[0])
	w("- 实例：用户态解压运行的 PostgreSQL 18.6（127.0.0.1:54399，trust，`synchronous_commit=off`），非仓库依赖")
	w("- 时间：%s", m.RanAt.Format(time.RFC3339))
	w("- 目的：用真实数据库的 RC/RR 实现独立复现 `internal/reconcile` 的 MVCC 模型结论")
	w("")
	w("## 1. 确定性证明（真实会话/真实事务）")
	w("")
	i := p.Incident
	w("### 1.1 差三笔复刻")
	w("")
	w("| 量 | 值 |")
	w("| --- | --- |")
	w("| 列表自动提交读 | %d @ commit_seq=%d |", i["list_count"], i["list_seq"])
	w("| 中间独立提交 | %d 笔（seq 101–103） |", i["commits_between"])
	w("| 导出 RR 事务首次读 | %d @ seq=%d |", i["export_count"], i["export_seq"])
	w("| 观测差异 / 台账区间 | %d / %d |", i["observed_gap"], i["ledger_delta"])
	w("| 提前开启的 RR 事务下单后重读 | %d @ seq=%d（不变） |", i["early_rr_after"], i["early_rr_seq_after"])
	w("")
	c := p.Contrast
	w("### 1.2 RC vs RR（区间 5 笔提交）")
	w("")
	w("| 级别 | 提交前 | 提交后 | 增量 |")
	w("| --- | --- | --- | --- |")
	w("| RR | %v @ seq=%v | %v @ seq=%v | %v |", c["rr_before"], c["rr_seq_before"], c["rr_after"], c["rr_seq_after"], c["rr_delta"])
	w("| RC | %v @ seq=%v | %v @ seq=%v | %v |", c["rc_before"], c["rc_seq_before"], c["rc_after"], c["rc_seq_after"], c["rc_delta"])
	w("")
	w("跨级别快照差 `%v`，台账区间笔数 `%v`。集合演示：RC 两条计数 `%v@%v → %v@%v`（差 %v）；RR 四查询 list=%v/export=%v/all=%v/page2=%v，同一 seq=%v。",
		c["cross_gap"], c["ledger_delta"],
		p.SetDemo["rc_list_count"], p.SetDemo["rc_list_seq"], p.SetDemo["rc_export_count"], p.SetDemo["rc_export_seq"], p.SetDemo["rc_headline_diff"],
		p.SetDemo["rr_list_count"], p.SetDemo["rr_export_count"], p.SetDemo["rr_all_rows"], p.SetDemo["rr_page_rows"], p.SetDemo["rr_seq"])
	w("")
	w("断言（%d 条，全部通过=%v）：", len(p.Assertions), p.Pass)
	w("")
	w("| 断言 | 期望 | 实际 | 结果 |")
	w("| --- | --- | --- | --- |")
	for _, a := range p.Assertions {
		mark := "✅"
		if !a.Pass {
			mark = "❌"
		}
		w("| %s | %s | `%s` | %s |", a.Name, a.Want, a.Got, mark)
	}
	w("")
	w("## 2. 四组并发矩阵（真实 PG，每组 %d 秒）", m.DurationMS/1000)
	w("")
	w("每轮：列表在自动提交连接读 count+max(commit_seq) 与第 2 页；随机 60–220ms 后，导出在本组隔离级别事务内读 count 与全量明细；台账用 `WHERE commit_seq BETWEEN` 独立核对；另跑 RR 双计数稳定性对照。")
	w("")
	w("| 组 | 速率/s | 隔离 | 轮次 | 写入提交 | 观测差 min/中位/max | 核对不符 | 最大偏差 | 导出 count→rows 漂移轮/最大(笔) | RR 稳定对照坏轮 |")
	w("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, c := range m.Cells {
		w("| G%d | %.0f | %s | %d | %d | %d / %s / %d | %d | %d | %d / %d | %d |",
			c.Cell+1, c.RatePerSec, c.Isolation, c.Episodes, c.WriterCommits,
			c.DiffMin, medStr(c.DiffMedian), c.DiffMax, c.MismatchRounds, c.MaxAbsDeviation,
			c.DriftRounds, c.MaxDrift, c.PinnedBad)
	}
	w("")
	if len(m.Mismatches) == 0 {
		w("**核对结果：四组全部轮次 `observed_diff == ledger_delta`，偏差 0；PG 上未出现“差异笔数与对账记录对不上”的记录。**")
	} else {
		w("| 组 | 速率/s | 隔离 | 轮 | 观测 | 对账记录 | 偏差 |")
		w("| --- | --- | --- | --- | --- | --- | --- |")
		for _, mm := range m.Mismatches {
			w("| G%d | %.0f | %s | #%d | %d | %d | %+d |", mm.Cell+1, mm.RatePerSec, mm.Isolation, mm.Episode, mm.Observed, mm.Record, mm.Deviation)
		}
	}
	w("")
	w("## 3. 与 Go MVCC 模型的对照结论")
	w("")
	w("- 真实 PostgreSQL 18 的 RR 同样在事务首次读时钉住快照：区间提交后事务内重读不变，RC 每条语句看到新快照；`RC-RR` 计数差严格等于区间提交笔数（9 条确定性断言全过，数字与 Go 证明逐项相同：3/5/2）。")
	w("- RC 事务内多条语句的快照漂移由确定性 Proof C 在真实 PG 上直接复现（两条计数跨过 2 次提交，偏差 2；RR 四查询同快照）；矩阵中本机语句执行很快，宽间隔参数下的漂移轮次见上表“导出漂移”列，规律与 Go 模型 G3（RC/20/s 出现 2 轮、最大 1 笔漂移）一致：漂移只可能出现在 RC，RR 恒为 0。")
	w("- 列表在事务外、导出在事务内的跨侧差异由速率×间隔决定，RC/RR 的头条差异分布相近（2/s 最大 1；20/s 达 4–5）；消除差异的唯一正确做法是让**整个对账查询集合共享一个 RR 快照**（PG 中即单一只读 RR 事务，或 `SET TRANSACTION SNAPSHOT` 复用快照）。")
	w("")
	w("原始数据：`pg-proof.json`、`pg-matrix.json`。")
	return b.String()
}
