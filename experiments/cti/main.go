package main

// 本实验对照两套持久层写法：
//
//  racy  先查后插：SELECT EXISTS -> （业务处理）-> INSERT，表上无唯一索引。
//  guard 唯一索引兜底：直接 INSERT，捕获 SQLSTATE 23505（unique_violation），
//        再按业务键读回已存在记录，预检完全不参与正确性。
//
// 四个业务键（校验集合中的每一项）：
//  order_no       订单号
//  payment_ref    支付流水号
//  idem_key       (tenant_id, 幂等键) 复合键
//  external_id    (tenant_id, 外部单号) 复合键
//
// 输出 JSON/CSV 供报告核对；数据库侧用 PostgreSQL 18 的 log_statement=all
// 与 log_error_verbosity=verbose 逐条记录，每个请求的 SQL 注释带
// phase/mode/c/trial/key/req，可与表内行、Go 侧观察值逐条对齐。

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const dsnDefault = "host=127.0.0.1 port=54398 user=ys dbname=cti"

// 两套表结构刻意保持一致，差别只在约束：
//
//	cti_racy   只有普通索引，没有唯一约束 —— 对应“先查后插”。
//	cti_guard  UNIQUE(key_kind,k1,k2)  —— 对应“唯一索引兜底”。
//
// 四个业务键都纳入唯一约束，即“必须转成唯一约束的校验集合”。
const schemaSQL = `
DROP TABLE IF EXISTS cti_racy;
DROP TABLE IF EXISTS cti_guard;
CREATE TABLE cti_racy (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    phase text NOT NULL, c int NOT NULL, trial int NOT NULL,
    key_kind text NOT NULL, k1 text NOT NULL, k2 text NOT NULL DEFAULT '',
    req int NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_cti_racy_lookup ON cti_racy (key_kind, k1, k2);
CREATE TABLE cti_guard (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    phase text NOT NULL, c int NOT NULL, trial int NOT NULL,
    key_kind text NOT NULL, k1 text NOT NULL, k2 text NOT NULL DEFAULT '',
    req int NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT uq_cti_guard_bizkey UNIQUE (key_kind, k1, k2)
);
`

var keyKinds = []string{"order_no", "payment_ref", "idem_key", "external_id"}

type phaseTag string

const (
	phaseNatural phaseTag = "natural"
	phaseBarrier phaseTag = "barrier"
	phaseSweep   phaseTag = "sweep"
)

func phaseCode(p phaseTag) string {
	switch p {
	case phaseNatural:
		return "N"
	case phaseBarrier:
		return "B"
	default:
		return "S"
	}
}

// keyVals 给每次运行生成互不碰撞的业务键值。c 与 trial 进入键值，
// 避免不同并发组之间互相同键，同时保持组内所有请求同键。
func keyVals(kind string, p phaseTag, c, trial int) (k1, k2 string) {
	tag := fmt.Sprintf("%s%d-%03d", phaseCode(p), c, trial)
	switch kind {
	case "order_no":
		return "ORD-" + tag, ""
	case "payment_ref":
		return "PAY-" + tag, ""
	case "idem_key":
		return "IK-" + tag, "acme"
	case "external_id":
		return "EXT-" + tag, "acme"
	}
	panic("unknown key kind " + kind)
}

func comment(p phaseTag, mode string, c, trial int, kind string, req int) string {
	return fmt.Sprintf("/* cti phase=%s mode=%s c=%d trial=%d key=%s req=%d */",
		p, mode, c, trial, kind, req)
}

type outcome struct {
	attempted bool // 真的执行了 INSERT
	conflict  bool // guard 模式下捕获到 23505 并完成冲突处理
	preExists bool // racy 模式预检命中，未插入
	err       error
}

func racyRequest(ctx context.Context, pool *pgxpool.Pool, p phaseTag, c, trial int, kind string, req int, bizDelay, jitter time.Duration, barrier *barrierState) outcome {
	cmt := comment(p, "racy", c, trial, kind, req)
	k1, k2 := keyVals(kind, p, c, trial)

	if jitter > 0 {
		time.Sleep(time.Duration(rand.Int64N(int64(jitter))))
	}

	var exists bool
	q := cmt + " SELECT EXISTS(SELECT 1 FROM cti_racy WHERE key_kind=$1 AND k1=$2 AND k2=$3)"
	if err := pool.QueryRow(ctx, q, kind, k1, k2).Scan(&exists); err != nil {
		return outcome{err: fmt.Errorf("precheck %s/%s: %w", kind, k1, err)}
	}
	if exists {
		return outcome{preExists: true}
	}

	if barrier != nil {
		barrier.arriveAndWait()
	} else if bizDelay > 0 {
		// 预检与插入之间的业务处理窗口。
		time.Sleep(bizDelay)
	}

	ins := cmt + " INSERT INTO cti_racy(phase,c,trial,key_kind,k1,k2,req) VALUES($1,$2,$3,$4,$5,$6,$7)"
	if _, err := pool.Exec(ctx, ins, string(p), c, trial, kind, k1, k2, req); err != nil {
		return outcome{attempted: true, err: fmt.Errorf("insert %s/%s: %w", kind, k1, err)}
	}
	return outcome{attempted: true}
}

func guardRequest(ctx context.Context, pool *pgxpool.Pool, p phaseTag, c, trial int, kind string, req int, jitter time.Duration) outcome {
	cmt := comment(p, "guard", c, trial, kind, req)
	k1, k2 := keyVals(kind, p, c, trial)
	if jitter > 0 {
		time.Sleep(time.Duration(rand.Int64N(int64(jitter))))
	}

	ins := cmt + " INSERT INTO cti_guard(phase,c,trial,key_kind,k1,k2,req) VALUES($1,$2,$3,$4,$5,$6,$7)"
	_, err := pool.Exec(ctx, ins, string(p), c, trial, kind, k1, k2, req)
	if err == nil {
		return outcome{attempted: true}
	}

	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return outcome{attempted: true, err: fmt.Errorf("insert %s/%s: %w", kind, k1, err)}
	}

	// 业务必须处理冲突：捕获唯一约束违例，按业务键读回胜者的记录。
	read := cmt + " SELECT id FROM cti_guard WHERE key_kind=$1 AND k1=$2 AND k2=$3"
	var id int64
	if err := pool.QueryRow(ctx, read, kind, k1, k2).Scan(&id); err != nil {
		return outcome{attempted: true, conflict: true, err: fmt.Errorf("conflict read-back %s/%s: %w", kind, k1, err)}
	}
	if id == 0 {
		return outcome{attempted: true, conflict: true, err: errors.New("conflict read-back returned empty")}
	}
	return outcome{attempted: true, conflict: true}
}

type barrierState struct {
	total int32
	n     int32
	ch    chan struct{}
	once  sync.Once
}

func newBarrier(total int) *barrierState {
	return &barrierState{total: int32(total), ch: make(chan struct{})}
}

func (b *barrierState) arriveAndWait() {
	if atomic.AddInt32(&b.n, 1) == b.total {
		b.once.Do(func() { close(b.ch) })
	}
	<-b.ch
}

// runConcurrent 启动 c 个同键请求；start 关闭时同时起跑，jitter 模拟到达抖动。
func runConcurrent(ctx context.Context, pool *pgxpool.Pool, mode string, p phaseTag, c, trial int, kind string, bizDelay, jitter time.Duration, withBarrier bool) []outcome {
	var bar *barrierState
	if withBarrier {
		bar = newBarrier(c)
	}
	start := make(chan struct{})
	out := make([]outcome, c)
	var wg sync.WaitGroup
	for i := 0; i < c; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if mode == "racy" {
				out[i] = racyRequest(ctx, pool, p, c, trial, kind, i, bizDelay, jitter, bar)
			} else {
				out[i] = guardRequest(ctx, pool, p, c, trial, kind, i, jitter)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	return out
}

// dbCount 查表里该 (phase,c,trial,key) 的实际行数。查询带独立注释，不计入 INSERT。
func dbCount(ctx context.Context, pool *pgxpool.Pool, table string, p phaseTag, c, trial int, kind string) (int64, error) {
	q := "/* cti_meta count */ SELECT count(*) FROM " + table + " WHERE phase=$1 AND c=$2 AND trial=$3 AND key_kind=$4"
	var n int64
	err := pool.QueryRow(ctx, q, string(p), c, trial, kind).Scan(&n)
	return n, err
}

type keyStat struct {
	Group       string `json:"group"`
	Mode        string `json:"mode"`
	Phase       string `json:"phase"`
	C           int    `json:"c"`
	Trial       int    `json:"trial"`
	Key         string `json:"key"`
	Requests    int    `json:"requests"`
	DBRows      int64  `json:"db_rows"`
	DBDups      int64  `json:"db_dups"`
	GoAttempts  int    `json:"go_attempts"`
	GoPreExists int    `json:"go_preexists"`
	GoConflicts int    `json:"go_conflicts"`
	GoErrors    int    `json:"go_errors"`
}

type groupSpec struct {
	mode    string
	c       int
	trials  int
	phase   phaseTag
	barrier bool
}

func groupName(s groupSpec) string {
	if s.phase == phaseBarrier {
		return fmt.Sprintf("%s-c%d-barrier", s.mode, s.c)
	}
	return fmt.Sprintf("%s-c%d", s.mode, s.c)
}

func main() {
	var (
		dsn       = flag.String("dsn", dsnDefault, "PostgreSQL DSN")
		outDir    = flag.String("out", "reports/cti/data", "输出目录")
		trials    = flag.Int("trials", 30, "每组每键的试验次数")
		biz       = flag.Duration("biz", 2*time.Millisecond, "预检与插入之间的业务处理耗时")
		jitter    = flag.Duration("jitter", 20*time.Millisecond, "并发请求到达抖动窗口")
		guarded   = flag.Bool("guarded", false, "只跑唯一索引组")
		racyOnly  = flag.Bool("racy", false, "只跑先查后插组")
		onlySweep = flag.Bool("sweeponly", false, "只跑概率-并发度扫描")
		doSchema  = flag.Bool("schema", false, "重建表后退出")
	)
	flag.Parse()

	ctx := context.Background()
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fatal(err)
	}

	schemaPool := newPool(ctx, *dsn, 2, "cti-schema")
	if _, err := schemaPool.Exec(ctx, schemaSQL); err != nil {
		fatal(fmt.Errorf("schema: %w", err))
	}
	schemaPool.Close()
	fmt.Fprintln(os.Stderr, "schema reset: cti_racy (no unique), cti_guard (unique)")
	if *doSchema {
		return
	}

	var specs []groupSpec
	if !*guarded && !*onlySweep {
		specs = append(specs,
			groupSpec{mode: "racy", c: 2, trials: *trials, phase: phaseNatural},
			groupSpec{mode: "racy", c: 100, trials: *trials, phase: phaseNatural},
		)
	}
	if !*racyOnly && !*onlySweep {
		specs = append(specs,
			groupSpec{mode: "guard", c: 2, trials: *trials, phase: phaseNatural},
			groupSpec{mode: "guard", c: 100, trials: *trials, phase: phaseNatural},
		)
	}

	var all []keyStat

	// 1) 四组：{racy,guard} × {2,100}，自然到达抖动。
	for _, sp := range specs {
		pool := newPool(ctx, *dsn, sp.c+8, "cti-"+groupName(sp))
		table := tableOf(sp.mode)
		for trial := 0; trial < sp.trials; trial++ {
			for _, kind := range keyKinds {
				outs := runConcurrent(ctx, pool, sp.mode, sp.phase, sp.c, trial, kind, *biz, *jitter, false)
				all = append(all, summarize(ctx, pool, table, groupName(sp), sp, trial, kind, outs))
			}
		}
		pool.Close()
		fmt.Fprintf(os.Stderr, "group %s done\n", groupName(sp))
	}

	// 2) 必然性证明：全部请求完成预检后放行插入，racy 重复数必然为 c-1；
	//    guard 同压下仍只有 1 行、c-1 次 23505，证明唯一索引能兜住最大冲突。
	if !*onlySweep {
		for _, mode := range []string{"racy", "guard"} {
			if mode == "racy" && *guarded {
				continue
			}
			if mode == "guard" && *racyOnly {
				continue
			}
			for _, c := range []int{2, 100} {
				sp := groupSpec{mode: mode, c: c, trials: 1, phase: phaseBarrier, barrier: true}
				pool := newPool(ctx, *dsn, c+8, "cti-"+groupName(sp))
				for trial := 0; trial < sp.trials; trial++ {
					for _, kind := range keyKinds {
						outs := runConcurrent(ctx, pool, sp.mode, sp.phase, c, trial, kind, 0, 0, true)
						all = append(all, summarize(ctx, pool, tableOf(sp.mode), groupName(sp), sp, trial, kind, outs))
					}
				}
				pool.Close()
				fmt.Fprintf(os.Stderr, "group %s done\n", groupName(sp))
			}
		}
	}

	// 3) 概率-并发度扫描：仅 racy，单键，自然抖动。
	if !*guarded {
		const sweepTrials = 50
		for _, c := range []int{1, 2, 4, 8, 16, 32, 64, 100} {
			sp := groupSpec{mode: "racy", c: c, trials: sweepTrials, phase: phaseSweep}
			pool := newPool(ctx, *dsn, c+8, "cti-sweep-c"+strconv.Itoa(c))
			dups := 0
			for trial := 0; trial < sweepTrials; trial++ {
				outs := runConcurrent(ctx, pool, sp.mode, sp.phase, c, trial, "order_no", *biz, *jitter, false)
				st := summarize(ctx, pool, tableOf(sp.mode), "sweep", sp, trial, "order_no", outs)
				all = append(all, st)
				if st.DBDups > 0 {
					dups++
				}
			}
			pool.Close()
			fmt.Fprintf(os.Stderr, "sweep c=%d P(dup)=%d/%d\n", c, dups, sweepTrials)
		}
	}

	if err := writeJSON(filepath.Join(*outDir, "runs.json"), all); err != nil {
		fatal(err)
	}
	if err := writeCSV(filepath.Join(*outDir, "reconcile.csv"), all); err != nil {
		fatal(err)
	}
	fmt.Fprintf(os.Stderr, "wrote %d rows to %s\n", len(all), *outDir)
}

func summarize(ctx context.Context, pool *pgxpool.Pool, table, group string, sp groupSpec, trial int, kind string, outs []outcome) keyStat {
	st := keyStat{
		Group: group, Mode: sp.mode, Phase: string(sp.phase), C: sp.c, Trial: trial,
		Key: kind, Requests: sp.c,
	}
	for _, o := range outs {
		if o.err != nil {
			st.GoErrors++
		}
		if o.attempted {
			st.GoAttempts++
		}
		if o.preExists {
			st.GoPreExists++
		}
		if o.conflict {
			st.GoConflicts++
		}
	}
	n, err := dbCount(ctx, pool, table, sp.phase, sp.c, trial, kind)
	if err != nil {
		fatal(fmt.Errorf("db count %s: %w", group, err))
	}
	st.DBRows = n
	if n > 0 {
		st.DBDups = n - 1
	}
	return st
}

func tableOf(mode string) string {
	if mode == "guard" {
		return "cti_guard"
	}
	return "cti_racy"
}

func newPool(ctx context.Context, dsn string, maxConns int, app string) *pgxpool.Pool {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		fatal(err)
	}
	cfg.MaxConns = int32(maxConns)
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	cfg.ConnConfig.RuntimeParams["application_name"] = app
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		fatal(err)
	}
	if err := pool.Ping(ctx); err != nil {
		fatal(fmt.Errorf("ping: %w", err))
	}
	return pool
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func writeCSV(path string, rows []keyStat) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	_ = w.Write([]string{"group", "mode", "phase", "c", "trial", "key", "requests", "db_rows", "db_dups", "go_attempts", "go_preexists", "go_conflicts", "go_errors"})
	for _, r := range rows {
		_ = w.Write([]string{r.Group, r.Mode, r.Phase, strconv.Itoa(r.C), strconv.Itoa(r.Trial), r.Key,
			strconv.Itoa(r.Requests), strconv.FormatInt(r.DBRows, 10), strconv.FormatInt(r.DBDups, 10),
			strconv.Itoa(r.GoAttempts), strconv.Itoa(r.GoPreExists), strconv.Itoa(r.GoConflicts), strconv.Itoa(r.GoErrors)})
	}
	return w.Error()
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
