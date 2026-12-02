// Command logcheck 把数据库服务端日志与表内实际行数逐条核对。
//
// 日志来自 PostgreSQL 18，log_statement=all、log_error_verbosity=verbose。
// 每条业务 SQL 的注释带有 phase/mode/c/trial/key/req，因此可以按
// (phase,mode,c,trial,key) 精确聚合：
//
//	LOG:  ... statement: /* cti ... */ INSERT ...   每次真正下发的插入
//	ERROR: 23505: duplicate key ...                  唯一约束冲突
//	STATEMENT: /* cti ... */ INSERT ...              失败语句的复述
//
// 核对项：
//  1. 日志 INSERT 次数 == Go 侧尝试次数
//  2. 日志 23505 次数 == Go 侧捕获冲突次数
//  3. 日志成功插入次数 == 表内实际行数
//  4. 表内重复条数 == 行数 - 1
package main

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
)

type runStat struct {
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

type logStat struct {
	Attempts   int
	Conflicts  int
	Successful int
}

type checkRow struct {
	Group          string `json:"group"`
	Mode           string `json:"mode"`
	C              int    `json:"c"`
	Trial          int    `json:"trial"`
	Key            string `json:"key"`
	Requests       int    `json:"requests"`
	DBRows         int64  `json:"db_rows"`
	DBDups         int64  `json:"db_dups"`
	LogAttempts    int    `json:"log_attempts"`
	LogConflicts   int    `json:"log_conflicts"`
	LogSuccessful  int    `json:"log_successful"`
	GoAttempts     int    `json:"go_attempts"`
	GoConflicts    int    `json:"go_conflicts"`
	RowDeviation   int64  `json:"row_deviation"`    // 行数 - 1（期望唯一一条）
	LogRowMismatch int64  `json:"log_row_mismatch"` // 日志成功插入 - 表内行数
	Status         string `json:"status"`           // ok / mismatch
	Reasons        string `json:"reasons,omitempty"`
}

const keyPat = `/\* cti phase=(\w+) mode=(\w+) c=(\d+) trial=(\d+) key=(\w+) req=(\d+) \*/`

var (
	reLogInsert  = regexp.MustCompile(`LOG:\s+\S+: statement: ` + keyPat + ` INSERT INTO (cti_racy|cti_guard)`)
	reStmtInsert = regexp.MustCompile(`STATEMENT:\s+` + keyPat + ` INSERT INTO (cti_racy|cti_guard)`)
	reErr        = regexp.MustCompile(`ERROR:\s+23505: duplicate key value violates unique constraint`)
	rePID        = regexp.MustCompile(`\[(\d+)\]`)
)

func main() {
	var (
		runs   = flag.String("runs", "reports/cti/data/runs.json", "实验输出 runs.json")
		logf   = flag.String("log", "/tmp/cti/pg.log", "PostgreSQL 服务端日志")
		outDir = flag.String("out", "reports/cti/data", "输出目录")
		from   = flag.Int64("from", 0, "从日志的该字节偏移开始解析")
	)
	flag.Parse()
	logPath = *logf
	if errs := run(*runs, *logf, *outDir, *from); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(os.Stderr, "error:", e)
		}
		os.Exit(1)
	}
}

var (
	runsPath, logPath, outPath string
	fromOffset                 int64
)

// run 是 main 的可测试主体。
func run(runs, logf, outDir string, from int64) []error {
	runsPath, logPath, outPath, fromOffset = runs, logf, outDir, from
	return reconcile(runs, logf, outDir, from)
}

func reconcile(runs, logf, outDir string, from int64) []error {
	var errs []error
	rows, err := loadRuns(runs)
	if err != nil {
		return append(errs, err)
	}
	logs, err := parseLog(logf, from)
	if err != nil {
		return append(errs, err)
	}

	var checks []checkRow
	var mismatch int
	for _, r := range rows {
		k := key(r.Phase, r.Mode, r.C, r.Trial, r.Key)
		l := logs[k]
		cr := checkRow{
			Group: r.Group, Mode: r.Mode, C: r.C, Trial: r.Trial, Key: r.Key,
			Requests: r.Requests, DBRows: r.DBRows, DBDups: r.DBDups,
			LogAttempts: l.Attempts, LogConflicts: l.Conflicts, LogSuccessful: l.Successful,
			GoAttempts: r.GoAttempts, GoConflicts: r.GoConflicts,
			RowDeviation: r.DBRows - 1,
		}
		cr.LogRowMismatch = int64(l.Successful) - r.DBRows
		var reasons []string
		if l.Attempts != r.GoAttempts {
			reasons = append(reasons, fmt.Sprintf("日志INSERT=%d Go尝试=%d", l.Attempts, r.GoAttempts))
		}
		if l.Conflicts != r.GoConflicts {
			reasons = append(reasons, fmt.Sprintf("日志23505=%d Go冲突=%d", l.Conflicts, r.GoConflicts))
		}
		if cr.LogRowMismatch != 0 {
			reasons = append(reasons, fmt.Sprintf("日志成功=%d 表内=%d", l.Successful, r.DBRows))
		}
		if r.Mode == "guard" && r.DBRows != 1 {
			reasons = append(reasons, fmt.Sprintf("唯一索引表出现了 %d 行", r.DBRows))
		}
		if r.GoErrors > 0 {
			reasons = append(reasons, fmt.Sprintf("Go 侧错误 %d", r.GoErrors))
		}
		if len(reasons) == 0 {
			cr.Status = "ok"
		} else {
			cr.Status = "mismatch"
			cr.Reasons = join(reasons)
			mismatch++
		}
		checks = append(checks, cr)
	}

	sort.SliceStable(checks, func(i, j int) bool {
		if checks[i].Group != checks[j].Group {
			return checks[i].Group < checks[j].Group
		}
		if checks[i].Trial != checks[j].Trial {
			return checks[i].Trial < checks[j].Trial
		}
		return checks[i].Key < checks[j].Key
	})

	// 每行 = 一个业务键 + c 个并发请求 + 一次试验，正是“压测时同一业务键”的口径。
	if err := writeJSON(filepath.Join(outDir, "checks.json"), checks); err != nil {
		return append(errs, err)
	}
	if err := writeDups(filepath.Join(outDir, "dups.csv"), checks); err != nil {
		return append(errs, err)
	}

	type agg struct {
		items, dupItems, totalDups, mismatches int
		requests, maxRows                      int
	}
	byGroup := map[string]*agg{}
	var order []string
	for _, c := range checks {
		if _, ok := byGroup[c.Group]; !ok {
			byGroup[c.Group] = &agg{}
			order = append(order, c.Group)
		}
		a := byGroup[c.Group]
		a.items++
		a.requests += c.Requests
		if c.DBDups > 0 {
			a.dupItems++
		}
		a.totalDups += int(c.DBDups)
		if c.Status == "mismatch" {
			a.mismatches++
		}
		if int(c.DBRows) > a.maxRows {
			a.maxRows = int(c.DBRows)
		}
	}
	sort.Strings(order)
	fmt.Printf("%-24s %6s %6s %8s %10s %8s %6s\n", "group", "items", "dupItm", "dupRows", "dupPerItem", "maxRows", "badLog")
	for _, g := range order {
		a := byGroup[g]
		fmt.Printf("%-24s %6d %6d %8d %10.2f %8d %6d\n",
			g, a.items, a.dupItems, a.totalDups, float64(a.totalDups)/float64(a.items), a.maxRows, a.mismatches)
	}
	fmt.Printf("\nchecked=%d mismatch=%d\n", len(checks), mismatch)
	if mismatch > 0 {
		return append(errs, fmt.Errorf("%d 行核对失败", mismatch))
	}
	return errs
}

func key(phase, mode string, c, trial int, kind string) string {
	return fmt.Sprintf("%s|%s|%d|%d|%s", phase, mode, c, trial, kind)
}

func loadRuns(path string) ([]runStat, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []runStat
	if err := json.Unmarshal(b, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("runs.json 为空")
	}
	return rows, nil
}

func parseLog(path string, from int64) (map[string]logStat, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if from > 0 {
		if _, err := f.Seek(from, 0); err != nil {
			return nil, err
		}
	}
	out := map[string]logStat{}
	pending := map[string]bool{} // pid -> 该连接上一条语句刚报 23505
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<22)
	for sc.Scan() {
		line := sc.Text()
		if m := reLogInsert.FindStringSubmatch(line); m != nil {
			s := out[key(m[1], m[2], atoi(m[3]), atoi(m[4]), m[5])]
			s.Attempts++
			out[key(m[1], m[2], atoi(m[3]), atoi(m[4]), m[5])] = s
			continue
		}
		if reErr.MatchString(line) {
			if pm := rePID.FindStringSubmatch(line); pm != nil {
				pending[pm[1]] = true
			}
			continue
		}
		if m := reStmtInsert.FindStringSubmatch(line); m != nil {
			pm := rePID.FindStringSubmatch(line)
			if pm != nil && pending[pm[1]] {
				k := key(m[1], m[2], atoi(m[3]), atoi(m[4]), m[5])
				s := out[k]
				s.Conflicts++
				out[k] = s
				delete(pending, pm[1])
			}
			continue
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for k, s := range out {
		s.Successful = s.Attempts - s.Conflicts
		out[k] = s
	}
	return out, nil
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func writeDups(path string, checks []checkRow) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	_ = w.Write([]string{"group", "c", "key", "trial", "requests", "db_rows", "dup_rows", "row_deviation", "log_insert", "log_23505", "log_ok", "status"})
	for _, c := range checks {
		if c.DBDups == 0 {
			continue
		}
		_ = w.Write([]string{c.Group, strconv.Itoa(c.C), c.Key, strconv.Itoa(c.Trial),
			strconv.Itoa(c.Requests), strconv.FormatInt(c.DBRows, 10), strconv.FormatInt(c.DBDups, 10),
			strconv.FormatInt(c.RowDeviation, 10), strconv.Itoa(c.LogAttempts), strconv.Itoa(c.LogConflicts),
			strconv.Itoa(c.LogSuccessful), c.Status})
	}
	return w.Error()
}

func join(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += "; "
		}
		out += x
	}
	return out
}

func fatal(err error) { fmt.Fprintln(os.Stderr, "error:", err); os.Exit(1) }
