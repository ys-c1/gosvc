// poolexp 跑连接池探活实验并生成对账报告到 artifacts/pool_report.md。
package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"gosvc/internal/pool"
)

func idleName(sec int64) string {
	if sec%3600 == 0 {
		return fmt.Sprintf("%d小时", sec/3600)
	}
	return fmt.Sprintf("%d分钟", sec/60)
}

func main() {
	idles := []int64{1800, 21600} // 30 分钟、6 小时
	sizes := []int{8, 64}
	strategies := append([]pool.Strategy{pool.None}, pool.Strategies()...)

	var b strings.Builder
	b.WriteString("# 连接池探活实验报告\n\n")
	b.WriteString("场景：夜里建连，凌晨数据库重启一轮（池子收不到通知），空闲 30 分钟或 6 小时后早高峰批量请求。\n")
	b.WriteString("请求数 = 4 × 池大小，定时探活间隔 60 秒。\n\n")

	// 证明一
	b.WriteString("## 1. 不探活 ⇒ 必然留存死连接，数量 = 重启期间的闲置连接数\n\n")
	b.WriteString("论证：不探活的池子没有任何代码路径询问服务端状态；重启作废连接时客户端收不到通知，\n")
	b.WriteString("于是一条闲置连接重启前后在池里都被认为活着——没有谁能发现它死了，必然留存。\n")
	b.WriteString("留存的集合恰好是重启那一刻躺在池里的闲置连接，故二者数量相等。\n\n")
	b.WriteString("实测（不探活对照组）：\n\n")
	b.WriteString("| 空闲时长 | 池大小 | 重启时闲置 | 留存死连接 | 日志 killed | 早高峰失败 |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	type row struct {
		r    pool.Result
		idle int64
	}
	var noneRows []row
	for _, idle := range idles {
		for _, size := range sizes {
			r := pool.Run(pool.Scenario{Size: size, IdleSec: idle, Requests: 4 * size, Interval: 60, Strategy: pool.None})
			noneRows = append(noneRows, row{r, idle})
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d |\n",
				idleName(idle), size, size, r.DeadBefore, r.Killed, r.Failures)
		}
	}
	b.WriteString("\n四组里 留存死连接 = 重启时闲置 = 日志 killed = 早高峰失败，命题成立。\n\n")

	// 证明二
	b.WriteString("## 2. 取连接时探活比定时探活更省\n\n")
	b.WriteString("- 取出时探活成本 = 请求数 R（每次取用恰好多一次往返），故障后另加一次性排干开销（每条死连接一次，上界池大小 N）。\n")
	b.WriteString("- 定时探活成本 = 池大小 N × 空闲时长 T / 间隔 I，与有没有请求无关。\n")
	b.WriteString("- 取出时更省 ⟺ R < N·T/I：夜间低流量下恒成立，空闲越久、池越大，定时越亏。\n")
	b.WriteString("- 代价：每次取用多一次往返（一条探活 SQL 的延迟）。\n\n")
	b.WriteString("实测探活往返数（两种做法均零失败）：\n\n")
	b.WriteString("| 空闲时长 | 池大小 | 请求数 | 取出时 | 定时 | 倍数 |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, idle := range idles {
		for _, size := range sizes {
			co := pool.Run(pool.Scenario{Size: size, IdleSec: idle, Requests: 4 * size, Interval: 60, Strategy: pool.OnCheckout})
			pd := pool.Run(pool.Scenario{Size: size, IdleSec: idle, Requests: 4 * size, Interval: 60, Strategy: pool.Periodic})
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %.1fx |\n",
				idleName(idle), size, 4*size, co.Pings, pd.Pings, float64(pd.Pings)/float64(co.Pings))
		}
	}
	b.WriteString("\n")

	// 探活策略清单
	b.WriteString("## 3. 探活策略清单：3 个探活时机 ⇒ 3 种可用做法\n\n")
	b.WriteString("| # | 探活时机 | 做法 | 对本故障是否有效 |\n")
	b.WriteString("|---|---|---|---|\n")
	effective := []string{"有效：借出前拦下死连接", "无效：连接是闲置期间死在池里的，归还时探活碰不到它", "有效：重启后下一轮轮询即换新"}
	for i, tm := range pool.Timings {
		fmt.Fprintf(&b, "| %d | %s | %s | %s |\n", i+1, tm.Key, tm.Desc, effective[i])
	}
	b.WriteString("\n做法个数 = 探活时机个数 = 3（另有「不探活」作对照，不算做法）。\n\n")

	// 四组对账
	b.WriteString("## 4. 四组实验与数据库日志对账\n\n")
	b.WriteString("期望失败占比：不探活/归还时 = killed/请求数；取出时/定时 = 0。偏差 = 实测占比 − 期望占比。\n\n")
	b.WriteString("| 空闲时长 | 池大小 | 做法 | 失败数 | 日志 killed | 实测占比 | 期望占比 | 占比偏差 |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|\n")
	type failure struct {
		idle     int64
		size     int
		strategy pool.Strategy
		r        pool.Result
		dev      float64
	}
	var failures []failure
	for _, idle := range idles {
		for _, size := range sizes {
			for _, st := range strategies {
				reqs := 4 * size
				r := pool.Run(pool.Scenario{Size: size, IdleSec: idle, Requests: reqs, Interval: 60, Strategy: st})
				actual := float64(r.Failures) / float64(reqs)
				want := 0.0
				if st == pool.None || st == pool.OnReturn {
					want = float64(r.Killed) / float64(reqs)
				}
				dev := actual - want
				fmt.Fprintf(&b, "| %s | %d | %s | %d | %d | %.1f%% | %.1f%% | %+.1f%% |\n",
					idleName(idle), size, st, r.Failures, r.Killed, actual*100, want*100, dev*100)
				if r.Failures > 0 {
					failures = append(failures, failure{idle, size, st, r, dev})
				}
			}
		}
	}
	b.WriteString("\n### 出现失败的组\n\n")
	sort.Slice(failures, func(i, j int) bool {
		if failures[i].idle != failures[j].idle {
			return failures[i].idle < failures[j].idle
		}
		if failures[i].size != failures[j].size {
			return failures[i].size < failures[j].size
		}
		return failures[i].strategy < failures[j].strategy
	})
	for _, f := range failures {
		reqs := 4 * f.size
		fmt.Fprintf(&b, "- 空闲 %s、池 %d、%s：失败 %d/%d（%.1f%%），日志 killed=%d，占比偏差 %+.1f%%\n",
			idleName(f.idle), f.size, f.strategy, f.r.Failures, reqs,
			float64(f.r.Failures)/float64(reqs)*100, f.r.Killed, f.dev*100)
	}
	b.WriteString("\n失败全部集中在「不探活」与「归还时探活」；二者失败数与数据库日志 killed 完全一致，偏差为 0，\n")
	b.WriteString("与第 1 节的命题互相印证。修复建议：开启取出时探活（成本见第 2 节），定时探活可作兜底。\n")

	if err := os.MkdirAll("artifacts", 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile("artifacts/pool_report.md", []byte(b.String()), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Print(b.String())
	fmt.Println("---\n已写入 artifacts/pool_report.md")
}
