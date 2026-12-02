package main

import (
	"fmt"
	"math/rand"

	"gosvc/internal/timeout"
)

// timeoutlab 跑四组超时层级实验：层数 {3, 5} × 配置 {倒挂, 放大}，
// 最外层一律 3 秒，输出日志一致率与链路追踪的对账结果。
func timeoutlab() {
	const o = 0.05 // 每层自身开销
	mk := func(ts ...float64) timeout.Chain {
		names := []string{"gateway", "l2", "l3", "l4", "svc"}
		c := timeout.Chain{}
		for i, t := range ts {
			c.Layers = append(c.Layers, timeout.Layer{Name: names[i], Timeout: t, Overhead: o})
		}
		return c
	}
	groups := []struct {
		name  string
		chain timeout.Chain
	}{
		{"A-3层-倒挂", mk(3, 4, 5)},
		{"B-3层-放大", mk(3, 2.5, 2)},
		{"C-5层-倒挂", mk(3, 3.5, 4, 4.5, 5)},
		{"D-5层-放大", mk(3, 2.75, 2.5, 2.25, 2)},
	}

	r := rand.New(rand.NewSource(20261203))
	samples := make([]float64, 20000)
	for i := range samples {
		samples[i] = 0.8 + 1.4*r.ExpFloat64() // 内层实际耗时，含长尾
	}

	fmt.Println("== 四组实验（最外层超时 3s，样本 20000） ==")
	for _, g := range groups {
		rep := g.chain.Run(g.name, samples)
		fmt.Println(rep.String())
	}

	fmt.Println("\n== 对不上的组：层数、违反约束与占比偏差 ==")
	for _, g := range groups {
		rep := g.chain.Run(g.name, samples)
		if rep.Deviation() == 0 {
			continue
		}
		fmt.Printf("%s 层数=%d 占比偏差=%.1f%%\n", rep.Name, len(g.chain.Layers), rep.Deviation()*100)
		for _, c := range g.chain.Constraints() {
			if !c.OK {
				fmt.Printf("  违反约束: t[%d]=%.2f 应大于 t[%d]+%.2f=%.2f\n",
					c.Outer, c.Actual, c.Inner, g.chain.Layers[c.Outer].Overhead, c.Need)
			}
		}
		for name, n := range rep.Cuts {
			fmt.Printf("  首先掐断: %s 共 %d 次\n", name, n)
		}
	}

	fmt.Println("\n== 代价：保住内层 5s 预算时最外层必须变长 ==")
	for _, n := range []int{3, 5} {
		need := 5 + float64(n-1)*(0.5+o) // 每层余量 0.5s
		fmt.Printf("层数=%d 最外层至少 %.2fs（用户等待上限从 3s 涨到 %.2fs）\n", n, need, need)
	}
}
