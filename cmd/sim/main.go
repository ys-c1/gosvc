// 可预借令牌桶的秒级离散仿真：整点 10 倍尖峰 + 债务恢复期。
//
// 模型（与 internal/mw/mw.go 的标准令牌桶同构，只把下限从 0 放到 -L）：
//
//	tokens 为净令牌余额：正=可消费，负=欠债，初始满桶 C=r。
//	每拍（1 秒）：
//	  尖峰期——允许预借，余额可穿过 0 变负，直到跌破地板 -L 才拒绝（吸收尖峰）；
//	  恢复期——余额为负说明上拍债务未清，本拍请求全拒，拍末补充的 r 个全部还债；
//	  拍末补充 r 个：欠债冲减（不截断负值），盈余截断到容量 C。
//
// 稳态还款速率 p=r（个/秒），恢复时长 R=ceil(D/r)，D 为尖峰结束时最大欠债。
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

type config struct {
	name     string
	r        int // 稳态速率：个/秒（=桶容量）
	spikeMul int // 尖峰倍数
	spikeT   int // 尖峰持续秒数
	borrowL  int // 预借上限 L，单位：个；<0 表示无上限（对照组）
	holdSec  int // 尖峰后继续观察的秒数
}

type result struct {
	maxDebt         int // 最大欠债（正数表示欠债个数）
	spikeAdmit      int // 尖峰期放行总数
	spikeDeny       int // 尖峰期拒绝总数
	recoverSec      int // 从尖峰结束到还清债务的秒数
	firstAdmitAfter int // 尖峰后首次有请求被放行的拍（相对尖峰末的偏移）
}

func run(c config, logf *os.File) result {
	tokens := float64(c.r)
	cap := float64(c.r)
	floor := -float64(c.borrowL)
	if c.borrowL < 0 {
		floor = -1e18 // 无上限对照组
	}
	var res result
	w := csv.NewWriter(logf)
	_ = w.Write([]string{"sec", "phase", "arrivals", "allowed", "denied", "debt", "next_tokens"})

	for t := 0; t < c.spikeT+c.holdSec; t++ {
		phase := "normal"
		arrivals := c.r
		if t < c.spikeT {
			phase = "spike"
			arrivals = c.r * c.spikeMul
		}

		allowed, denied := 0, 0
		inSpike := t < c.spikeT
		for i := 0; i < arrivals; i++ {
			if !inSpike && tokens < 0 { // 恢复期：债务未清，拒绝
				denied++
				continue
			}
			if tokens <= floor { // 跌破预借地板，拒绝
				denied++
				continue
			}
			tokens--
			allowed++
		}

		debt := 0
		if tokens < 0 {
			debt = int(-tokens)
		}
		if debt > res.maxDebt {
			res.maxDebt = debt
		}
		if t < c.spikeT {
			res.spikeAdmit += allowed
			res.spikeDeny += denied
		} else if allowed > 0 && res.firstAdmitAfter == 0 {
			res.firstAdmitAfter = t - c.spikeT
		}

		tokens += float64(c.r) // 拍末补充并结转
		if tokens > cap {
			tokens = cap
		}
		_ = w.Write([]string{
			strconv.Itoa(t), phase, strconv.Itoa(arrivals),
			strconv.Itoa(allowed), strconv.Itoa(denied),
			strconv.Itoa(debt), strconv.Itoa(int(tokens)),
		})
	}
	w.Flush()
	res.recoverSec = (res.maxDebt + c.r - 1) / c.r // ceil(D/r)
	return res
}

// fromLog 只凭生成的 CSV 日志反算关键指标，用于"仿真结果与限流日志核对"。
func fromLog(path string, spikeT int) (maxDebt, firstAdmit int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return 0, 0, err
	}
	firstAdmit = -1
	for _, rec := range rows[1:] {
		t, _ := strconv.Atoi(rec[0])
		allowed, _ := strconv.Atoi(rec[3])
		debt, _ := strconv.Atoi(rec[5])
		if debt > maxDebt {
			maxDebt = debt
		}
		if t >= spikeT && allowed > 0 && firstAdmit < 0 {
			firstAdmit = t - spikeT
		}
	}
	return maxDebt, firstAdmit, nil
}

func main() {
	outDir := flag.String("out", "artifacts", "日志输出目录")
	flag.Parse()

	const r, spikeMul, spikeT, hold = 10, 10, 60, 660
	// 两个预借上限：5 秒额度、60 秒额度（换算成令牌个数）。
	limits := []struct {
		label string
		tokens int
	}{
		{"上限5s", 5 * r},
		{"上限60s", 60 * r},
	}
	// 两个可接受恢复期（预算）：1 分钟、10 分钟。
	budgets := []struct {
		label string
		secs  int
	}{
		{"恢复期1min", 60},
		{"恢复期10min", 600},
	}

	sf, _ := os.Create(filepath.Join(*outDir, "sim_summary.txt"))
	defer sf.Close()
	fmt.Fprintf(sf, "参数: r=%d/s  尖峰=%dx  尖峰时长=%ds  观察=%ds  还款速率 p=r=%d/s\n",
		r, spikeMul, spikeT, hold, r)
	fmt.Fprintf(sf, "预借上限 L 以令牌个计，括号内为折合秒额度 L/r\n\n")

	type simRow struct {
		label string
		L     int
		res   result
	}
	var sims []simRow

	for _, lm := range limits {
		path := filepath.Join(*outDir, "ratelimit_"+lm.label+".csv")
		logf, err := os.Create(path)
		if err != nil {
			panic(err)
		}
		res := run(config{
			r: r, spikeMul: spikeMul, spikeT: spikeT,
			borrowL: lm.tokens, holdSec: hold,
		}, logf)
		logf.Close()
		sims = append(sims, simRow{lm.label, lm.tokens, res})

		// 从日志独立反算并核对
		logDebt, logFirst, err := fromLog(path, spikeT)
		if err != nil {
			panic(err)
		}
		match := logDebt == res.maxDebt && logFirst == res.firstAdmitAfter
		fmt.Fprintf(sf, "[%s] L=%d个(=%ds额度)  仿真 D=%d R=%ds 首放偏移=%d | 日志反算 D=%d 首放=%d | 核对一致=%v\n",
			lm.label, lm.tokens, lm.tokens/r,
			res.maxDebt, res.recoverSec, res.firstAdmitAfter,
			logDebt, logFirst, match)
	}
	fmt.Fprintln(sf)

	// 对照组：不设预借上限，贴近事故现状。
	unlimPath := filepath.Join(*outDir, "ratelimit_unlim.csv")
	ulog, _ := os.Create(unlimPath)
	ures := run(config{r: r, spikeMul: spikeMul, spikeT: spikeT, borrowL: -1, holdSec: hold}, ulog)
	ulog.Close()
	fmt.Fprintf(sf, "[对照组 无预借上限] D=%d R=%ds（=%.1f分钟）尖峰放行=%d 拒绝=%d\n\n",
		ures.maxDebt, ures.recoverSec, float64(ures.recoverSec)/60, ures.spikeAdmit, ures.spikeDeny)

	// 四组（2 上限 × 2 恢复期）核对表
	fmt.Fprintln(sf, "=== 四组参数核对：恢复时长 R 与可接受恢复期预算 ===")
	fmt.Fprintf(sf, "%-10s %-12s %8s %8s %10s %s\n",
		"预借上限", "恢复预算", "欠债D", "需要R", "预算(秒)", "结论(超时写差值)")
	for _, s := range sims {
		for _, bg := range budgets {
			diff := s.res.recoverSec - bg.secs
			conclusion := "达标"
			if diff > 0 {
				conclusion = fmt.Sprintf("超时：上限=%s 时长=%ds 差值=+%ds",
					s.label, s.res.recoverSec, diff)
			}
			fmt.Fprintf(sf, "%-10s %-12s %8d %8d %10d %s\n",
				s.label, bg.label, s.res.maxDebt, s.res.recoverSec, bg.secs, conclusion)
		}
	}
	fmt.Fprintln(sf)

	// 恒等式核对
	fmt.Fprintln(sf, "=== 恒等式核对：p·R = D，且 L = p·R_max（两参数不独立）===")
	for _, s := range sims {
		pr := r * s.res.recoverSec
		fmt.Fprintf(sf, "%-8s D=%4d  p·R=%d×%d=%4d  成立=%v | L=%d  p·(L/r)=%d×%d=%d\n",
			s.label, s.res.maxDebt, r, s.res.recoverSec, pr, pr == s.res.maxDebt,
			s.L, r, s.L/r, s.L)
	}
	fmt.Fprintf(sf, "%-8s D=%4d  p·R=%d×%d=%4d  成立=%v\n",
		"无上限", ures.maxDebt, r, ures.recoverSec, r*ures.recoverSec,
		r*ures.recoverSec == ures.maxDebt)
}
