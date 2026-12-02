// Command ringlab 运行环调用放大实验台：
//
//	go run ./cmd/ringlab [outDir]
//
// 默认产物目录 artifacts/ringlab。运行结束打印四组摘要与声明检查；
// 任一检查失败以退出码 2 结束（与 make test 互补，便于 CI/对账脚本调用）。
package main

import (
	"fmt"
	"os"

	"gosvc/internal/ringlab"
)

func main() {
	out := ringlab.ArtifactDir
	if len(os.Args) > 1 {
		out = os.Args[1]
	}
	res, err := ringlab.RunAll(ringlab.SpecOptions(out))
	if err != nil {
		fmt.Fprintln(os.Stderr, "ringlab 运行失败:", err)
		os.Exit(1)
	}

	fmt.Printf("ringlab 产物已写入 %s\n", out)
	for _, g := range res.Groups {
		fmt.Printf("  %s L=%d K=%d timeout=%ss uncut_records=%d theory=%d "+
			"baseline=%d delta=%+d cutSet=%s cutSyncRows=%d cutAsyncRows=%d cycleAfterCut=%v\n",
			g.GroupID, g.Length, g.Laps, fmt.Sprintf("%.0f", g.TimeoutSec),
			g.UncutRows, g.Theory.Total, g.Theory.BaselineTotal, g.Theory.DeltaTotal,
			ringlabIDs(g.CutSetIDs), g.CutSyncAttemptRows, g.CutAsyncRows, g.CycleAfterCutSet)
	}
	if res.Realtime != nil {
		fmt.Printf("  realtime: %s passed=%v elapsed=%dms timeouts=%d/%d\n",
			res.Realtime.Edge, res.Realtime.Passed, res.Realtime.ElapsedMS,
			res.Realtime.TimeoutCount, res.Realtime.MaxAttempts)
	}
	if res.AsyncDemo != nil {
		fmt.Printf("  async-demo: dedup passed=%v (effects=%d dup-suppressed=%d); retry passed=%v (attempts=%d)\n",
			res.AsyncDemo.Dedup.Passed, res.AsyncDemo.Dedup.TotalEffects,
			res.AsyncDemo.Dedup.DuplicateSuppressed,
			res.AsyncDemo.Retry.Passed, res.AsyncDemo.Retry.DeliveryAttempts)
	}
	for _, c := range res.Checks {
		if !c.Pass {
			fmt.Printf("  FAIL %s: %s | %s\n", c.ID, c.Name, c.Detail)
		}
	}
	fmt.Printf("declaration checks: %d, all_passed=%v\n", len(res.Checks), res.AllPassed)
	if !res.AllPassed {
		os.Exit(2)
	}
}

func ringlabIDs(ids []string) string {
	s := "["
	for i, id := range ids {
		if i > 0 {
			s += ","
		}
		s += id
	}
	return s + "]"
}
