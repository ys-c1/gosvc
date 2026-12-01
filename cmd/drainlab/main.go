// Command drainlab 一键运行四组长轮询停机核对：
// 真实套接字顺序证据 → 四组虚拟时钟回放 → 网关记录/CSV/JSON/Markdown 产物。
//
//	go run ./cmd/drainlab [--out artifacts/drainlab]
//
// 任一声明检查失败时以非零码退出，供 make verify 与平台验证脚本判定。
package main

import (
	"flag"
	"fmt"
	"os"

	"gosvc/internal/drainlab"
	"gosvc/internal/shutdown"
)

func main() {
	out := flag.String("out", "artifacts/drainlab", "产物输出目录")
	skipLive := flag.Bool("skip-live", false, "跳过真实回环套接字演练（仅虚拟时钟四组核对）")
	flag.Parse()

	var live *shutdown.LiveProof
	if !*skipLive {
		p, err := shutdown.RunLiveProof()
		if err != nil {
			fmt.Fprintln(os.Stderr, "真实套接字演练启动失败:", err)
			os.Exit(1)
		}
		live = p
		if err := shutdown.WriteLiveProof(*out, p); err != nil {
			fmt.Fprintln(os.Stderr, "写 live-ordering.json 失败:", err)
			os.Exit(1)
		}
		for _, sc := range p.Scenarios {
			fmt.Printf("[live] %-38s pass=%-5v client_200=%-5v elapsed=%dms checks=%d/%d\n",
				sc.ID, sc.Pass, sc.ClientGotResponse && sc.ClientStatusCode == 200,
				sc.ElapsedMS, passCount(sc), len(sc.Checks))
		}
	}

	rec, err := drainlab.Run(*out, live)
	if err != nil {
		fmt.Fprintln(os.Stderr, "drainlab 运行失败:", err)
		os.Exit(1)
	}

	fmt.Println()
	fmt.Printf("%-4s %8s %8s | %-26s | %-10s | %-12s | %s\n",
		"组", "P(s)", "D(s)", "网关漏接(cut)", "解析核对Δ", "次数偏差", "正序同D/反解D*")
	for _, g := range rec.Groups {
		fmt.Printf("%-4s %8d %8d | cut=%-3d served=%-3d refused=%-3d | Δcheck=%+d   | Δcount=%-3d | %d / %d\n",
			g.Group.ID, g.Group.PollMS/1000, g.Group.CapMS/1000,
			g.Buggy.CutGateway, g.Buggy.Served, g.Buggy.Refused,
			g.Buggy.CheckDelta, g.Buggy.CountDeviation,
			g.CorrectCap.Cut, g.CorrectBound.Cut)
	}
	fmt.Println()
	for _, c := range rec.Claims {
		mark := "PASS"
		if !c.Pass {
			mark = "FAIL"
		}
		fmt.Printf("[%s] %s — %s\n", mark, c.ID, c.Detail)
	}
	fmt.Printf("\n产物目录: %s\n", *out)
	fmt.Printf("all_passed=%v\n", rec.AllPassed)
	if !rec.AllPassed {
		os.Exit(2)
	}
}

func passCount(sc *shutdown.LiveScenario) int {
	n := 0
	for _, c := range sc.Checks {
		if c.Pass {
			n++
		}
	}
	return n
}
