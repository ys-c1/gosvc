// 四组补偿回查对账演示：N=0/1/3/5，重试间隔 200ms。
//
//	go run ./cmd/recon
package main

import (
	"fmt"
	"time"

	"gosvc/internal/recon"
)

func main() {
	interval := 200 * time.Millisecond
	groups := []int{0, 1, 3, 5}
	fmt.Println("================ 确定性故障：前 3 次补偿必失败，第 4 次恢复 ================")
	fmt.Println("场景：单笔 100 元取消退款，前 3 次补偿只写流水未动账面")
	for _, g := range recon.RunDeterministic(groups, interval, 3) {
		fmt.Println(recon.FormatGroup(g))
	}

	fmt.Println()
	fmt.Println("================ 蒙特卡洛：单次补偿失败率 30%，每组 1000 笔 ================")
	fmt.Println("理论残差笔数 = 1000 × 0.3^(N+1)：300 / 90 / 8.1 / 0.729")
	for _, g := range recon.RunMonteCarlo(groups, interval, 0.3, 1000, 20261202) {
		fmt.Println(recon.FormatGroup(g))
	}
}
