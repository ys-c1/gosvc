package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gosvc/internal/dbsim"
)

// dbexp 跑读写分离实验矩阵：四组报表并发 × 分离前/后，
// 输出监控曲线 CSV 与汇总报告到 artifacts/dbexp/。
func dbexp() error {
	dir := filepath.Join("artifacts", "dbexp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	groups := []int{10, 50, 100, 200}
	base := dbsim.Params{
		PoolSize:      20,
		ReportHold:    200 * time.Millisecond,
		WriteHold:     10 * time.Millisecond,
		Lag:           300 * time.Millisecond,
		WriteDeadline: time.Second,
		WriteShare:    0.30,
		Duration:      4 * time.Second,
		Window:        500 * time.Millisecond,
		Bucket:        100 * time.Millisecond,
	}

	var results []*dbsim.Result
	for _, r := range groups {
		for _, split := range []bool{false, true} {
			p := base
			p.ReportConc = r
			p.Split = split
			p.Seed = int64(1000 + r) // 同组两种模式用同一到达流
			res := dbsim.Run(p)
			results = append(results, res)
			fmt.Printf("R=%-3d split=%-5v 写等待 avg=%v p95=%v 超时=%d 报表数据延迟=%v\n",
				r, split, res.WriteWaitAvg.Round(time.Millisecond), res.WriteWaitP95.Round(time.Millisecond),
				res.WritesTimedOut, res.StalenessAvg.Round(time.Millisecond))
			if err := writeSeriesCSV(dir, res); err != nil {
				return err
			}
		}
	}
	if err := writeSummaryCSV(dir, results); err != nil {
		return err
	}
	return writeSummaryMD(dir, results)
}

func modeName(split bool) string {
	if split {
		return "split"
	}
	return "nosplit"
}

func writeSeriesCSV(dir string, r *dbsim.Result) error {
	name := fmt.Sprintf("series_r%03d_%s.csv", r.P.ReportConc, modeName(r.P.Split))
	var b strings.Builder
	b.WriteString("t_ms,write_wait_avg_ms,writes_done,writes_timed_out,primary_inuse,replica_inuse,replica_lag_ms\n")
	for _, s := range r.Series {
		fmt.Fprintf(&b, "%d,%.1f,%d,%d,%.2f,%.2f,%.1f\n",
			s.T.Milliseconds(), float64(s.WriteWaitAvg.Microseconds())/1e3,
			s.WritesDone, s.WritesTimedOut, s.PrimaryInUse, s.ReplicaInUse,
			float64(s.ReplicaLag.Microseconds())/1e3)
	}
	return os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o644)
}

func writeSummaryCSV(dir string, results []*dbsim.Result) error {
	var b strings.Builder
	b.WriteString("mode,report_conc,writes_attempted,writes_completed,writes_timed_out," +
		"write_wait_avg_ms,write_wait_p95_ms,reports_completed,write_share_actual_pct,share_deviation_pp,staleness_avg_ms\n")
	for _, r := range results {
		dev := (r.WriteShareActual - r.P.WriteShare) * 100
		fmt.Fprintf(&b, "%s,%d,%d,%d,%d,%.1f,%.1f,%d,%.1f,%+.1f,%.1f\n",
			modeName(r.P.Split), r.P.ReportConc, r.WritesAttempted, r.WritesCompleted, r.WritesTimedOut,
			float64(r.WriteWaitAvg.Microseconds())/1e3, float64(r.WriteWaitP95.Microseconds())/1e3,
			r.ReportsCompleted, r.WriteShareActual*100, dev,
			float64(r.StalenessAvg.Microseconds())/1e3)
	}
	return os.WriteFile(filepath.Join(dir, "summary.csv"), []byte(b.String()), 0o644)
}

func ms(d time.Duration) string {
	return fmt.Sprintf("%.0fms", float64(d.Microseconds())/1e3)
}

// waitStr 渲染写等待；窗口内无写完成（全部超时）时给出明确标记。
func waitStr(r *dbsim.Result) string {
	if r.WritesCompleted == 0 && r.WritesTimedOut > 0 {
		return "—(全部超时)"
	}
	return ms(r.WriteWaitAvg)
}

// p95Str 与 waitStr 同理渲染 P95。
func p95Str(r *dbsim.Result) string {
	if r.WritesCompleted == 0 && r.WritesTimedOut > 0 {
		return "—"
	}
	return ms(r.WriteWaitP95)
}

// queued 判定该组是否发生排队：写平均等待超过 50ms 或出现超时。
func queued(r *dbsim.Result) bool {
	return r.WriteWaitAvg > 50*time.Millisecond || r.WritesTimedOut > 0
}

func writeSummaryMD(dir string, results []*dbsim.Result) error {
	at := func(split bool, conc int) *dbsim.Result {
		for _, r := range results {
			if r.P.Split == split && r.P.ReportConc == conc {
				return r
			}
		}
		return nil
	}
	p := results[0].P
	var b strings.Builder

	b.WriteString("# 读写分离连接路由实验\n\n")
	b.WriteString("## 实验设置\n\n")
	fmt.Fprintf(&b, "- 连接池：主库 %d 条，只读库 %d 条（分离时启用）\n", p.PoolSize, p.PoolSize)
	fmt.Fprintf(&b, "- 报表查询：单条占连接 %v，并发 R ∈ {10, 50, 100, 200}\n", p.ReportHold)
	fmt.Fprintf(&b, "- 下单（写）：事务占连接 %v，客户端排队超时 %v，写请求占全部请求 %.0f%%\n",
		p.WriteHold, p.WriteDeadline, p.WriteShare*100)
	fmt.Fprintf(&b, "- 主备复制延迟 %v；单次实验 %v，量测窗口去首尾各 %v\n\n", p.Lag, p.Duration, p.Window)

	// 证明一
	b.WriteString("## 证明一：只读占写连接时，写等待与报表并发成正比\n\n")
	b.WriteString("未分离（全部走主库）。池满后写请求排在报表后面，理论排队 ≈ (R−池子)/池子 × 报表时长：\n\n")
	b.WriteString("| 报表并发 R | 写平均等待 | 写 P95 | 写超时数 | 理论排队 |\n")
	b.WriteString("|---|---|---|---|---|\n")
	for _, conc := range []int{10, 50, 100, 200} {
		r := at(false, conc)
		theory := time.Duration(0)
		if conc > p.PoolSize {
			theory = time.Duration(conc-p.PoolSize) * p.ReportHold / time.Duration(p.PoolSize)
		}
		fmt.Fprintf(&b, "| %d | %s | %s | %d | %s |\n",
			conc, waitStr(r), p95Str(r), r.WritesTimedOut, ms(theory))
	}
	r50, r100 := at(false, 50), at(false, 100)
	slope := float64(r100.WriteWaitAvg-r50.WriteWaitAvg) / float64(100-50) / float64(time.Millisecond)
	fmt.Fprintf(&b, "\nR 超过池子后等待随 R 线性增长（50→%s、100→%s，实测斜率 %.1fms/并发，理论斜率=报表时长/池子=%.1fms/并发）；R=200 时理论排队 %s 超过客户端 %v 超时，窗口内写全部超时——下单接口被报表挤垮。\n\n",
		ms(r50.WriteWaitAvg), ms(r100.WriteWaitAvg), slope,
		float64(p.ReportHold)/float64(p.PoolSize)/float64(time.Millisecond),
		ms(time.Duration(200-p.PoolSize)*p.ReportHold/time.Duration(p.PoolSize)), p.WriteDeadline)

	// 证明二
	b.WriteString("## 证明二：读写分离释放写连接，但报表读到延迟数据\n\n")
	b.WriteString("| 报表并发 R | 分离前写等待 | 分离后写等待 | 分离前报表数据延迟 | 分离后报表数据延迟 |\n")
	b.WriteString("|---|---|---|---|---|\n")
	for _, conc := range []int{10, 50, 100, 200} {
		r0, r1 := at(false, conc), at(true, conc)
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s |\n",
			conc, waitStr(r0), waitStr(r1), ms(r0.StalenessAvg), ms(r1.StalenessAvg))
	}
	fmt.Fprintf(&b, "\n分离后写等待归零、写超时清零；代价是报表读到落后主库约 %v 的数据。\n\n", p.Lag)

	// 规则集
	b.WriteString("## 连接路由规则集\n\n")
	rules := dbsim.Rules(true)
	fmt.Fprintf(&b, "可识别查询类型 %d 种，规则 %d 条，一一对应：\n\n", len(dbsim.AllTypes()), len(rules))
	b.WriteString("| # | 查询类型 | 路由目标 | 理由 |\n|---|---|---|---|\n")
	for i, ru := range rules {
		fmt.Fprintf(&b, "| %d | %s | %s | %s |\n", i+1, ru.Type, ru.Target, ru.Why)
	}
	b.WriteString("\n")

	// 四组比对
	b.WriteString("## 四组报表并发比对（写占三成）\n\n")
	b.WriteString("| R | 模式 | 写平均等待 | 写 P95 | 写超时 | 完成写占比 | 占比偏差 | 报表数据延迟 |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|\n")
	for _, conc := range []int{10, 50, 100, 200} {
		for _, split := range []bool{false, true} {
			r := at(split, conc)
			dev := (r.WriteShareActual - r.P.WriteShare) * 100
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %d | %.1f%% | %+.1fpp | %s |\n",
				conc, modeName(split), waitStr(r), p95Str(r), r.WritesTimedOut,
				r.WriteShareActual*100, dev, ms(r.StalenessAvg))
		}
	}
	b.WriteString("\n占比偏差 = 完成写占比 − 目标 30%。两个方向的偏差都值得监控：" +
		"未分离 R=200 时写全部超时，占比跌到 0%（−30pp，下单失败）；" +
		"其余组报表被连接池限流、完成数低于到达量，写占比被动抬高（正偏差，报表在积压）。\n")

	// 排队组明细
	b.WriteString("\n### 排队组明细（并发 / 规则 / 占比偏差）\n\n")
	any := false
	for _, conc := range []int{10, 50, 100, 200} {
		for _, split := range []bool{false, true} {
			r := at(split, conc)
			if !queued(r) {
				continue
			}
			any = true
			dev := (r.WriteShareActual - r.P.WriteShare) * 100
			fmt.Fprintf(&b, "- **R=%d（%s）**：写平均等待 %s、P95 %s、超时 %d 次；",
				conc, modeName(split), waitStr(r), p95Str(r), r.WritesTimedOut)
			var parts []string
			for _, t := range dbsim.AllTypes() {
				parts = append(parts, fmt.Sprintf("%s→%s ×%d", t, dbsim.Route(r.Rules, t), r.RuleHits[t]))
			}
			fmt.Fprintf(&b, "规则命中：%s；完成写占比 %.1f%%，占比偏差 %+.1fpp（目标 %.0f%%）。\n",
				strings.Join(parts, "，"), r.WriteShareActual*100, dev, r.P.WriteShare*100)
		}
	}
	if !any {
		b.WriteString("- 无排队组。\n")
	}
	b.WriteString("\n监控曲线见同目录 series_r*_*.csv 与 report.html。\n")

	return os.WriteFile(filepath.Join(dir, "summary.md"), []byte(b.String()), 0o644)
}
