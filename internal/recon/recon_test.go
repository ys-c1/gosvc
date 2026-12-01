package recon

import (
	"testing"
	"time"
)

var groups = []int{0, 1, 3, 5}

const iv = 200 * time.Millisecond

// TestDeterministicReconcile 确定性故障（前 3 次补偿必失败，第 4 次恢复）：
// 逐组给出可复现的差异笔数、窗口与差值，直接核对账面与流水。
func TestDeterministicReconcile(t *testing.T) {
	res := RunDeterministic(groups, iv, 3)
	// N=0：只尝试 1 次即放弃 → 永久差异 -100（无 sleep，实测窗口 0，语义永久）。
	// N=1：尝试 2 次仍失败 → 差异 -100，已等 200ms。
	// N=3：第 4 次尝试成功 → 窗口 600ms，残差 0。
	// N=5：第 4 次即成功 → 窗口同为 600ms，多配的 2 次回查用不上。
	want := []struct {
		attempts, residual int
		window             time.Duration
	}{
		{1, 1, 0}, {2, 1, iv}, {4, 0, 3 * iv}, {4, 0, 3 * iv},
	}
	for i, g := range res {
		if g.MaxAttempts != want[i].attempts {
			t.Errorf("N=%d 尝试次数=%d 期望 %d", g.Rechecks, g.MaxAttempts, want[i].attempts)
		}
		if g.ResidualCount != want[i].residual || g.ResidualSum != -100*want[i].residual {
			t.Errorf("N=%d 差异笔数=%d 差值=%d 期望笔数=%d", g.Rechecks, g.ResidualCount, g.ResidualSum, want[i].residual)
		}
		if g.AlertCount != want[i].residual {
			t.Errorf("N=%d 上报数=%d 应等于差异笔数 %d", g.Rechecks, g.AlertCount, want[i].residual)
		}
		lo, hi := want[i].window, want[i].window+150*time.Millisecond
		if g.MaxWindow < lo || g.MaxWindow > hi {
			t.Errorf("N=%d 窗口=%v 期望约 %v", g.Rechecks, g.MaxWindow, want[i].window)
		}
		t.Log(FormatGroup(g))
	}
}

// TestMonteCarloReconcile 概率故障（单次补偿失败率 30%，每组 200 笔）：
// 理论残差笔数 = 200×0.3^(N+1)：60 / 42 / 17.4 / 6.96，超过 3 次后收益递减。
func TestMonteCarloReconcile(t *testing.T) {
	const trials = 1000
	res := RunMonteCarlo(groups, iv, 0.3, trials, 20261202)
	want := []float64{300, 90, 8.1, 0.729}
	prev := trials + 1
	for i, g := range res {
		// 每笔两条流水（扣款+退款），补偿重试不重复写流水。
		if g.JournalEntries != 2*trials {
			t.Errorf("N=%d 流水笔数=%d 期望 %d", g.Rechecks, g.JournalEntries, 2*trials)
		}
		// 上报数必须等于残留差异笔数：失败一笔都不许吞。
		if g.AlertCount != g.ResidualCount {
			t.Errorf("N=%d 上报=%d 差异笔数=%d，二者必须相等", g.Rechecks, g.AlertCount, g.ResidualCount)
		}
		// 差异笔数单调下降，且与理论值的相对偏差不超过 25%（小样本下放宽）。
		d := float64(g.ResidualCount) - want[i]
		tol := want[i] * 0.25
		if tol < 3 {
			tol = 3
		}
		if d > tol || d < -tol {
			t.Errorf("N=%d 差异笔数=%d 理论 %.3f（容差 ±%.1f）", g.Rechecks, g.ResidualCount, want[i], tol)
		}
		if g.ResidualCount >= prev {
			t.Errorf("N=%d 残差 %d 未比上一组 %d 下降", g.Rechecks, g.ResidualCount, prev)
		}
		prev = g.ResidualCount
		// 虚拟时钟：N 次回查对应 N 次 sleep（最后一次失败后不再等），最大窗口=N×间隔。
		wantMax := time.Duration(g.Rechecks) * iv
		if g.MaxWindow != wantMax {
			t.Errorf("N=%d 最大窗口=%v 期望 %v", g.Rechecks, g.MaxWindow, wantMax)
		}
		t.Logf("%s 理论残差=%.3f 笔", FormatGroup(g), want[i])
	}
	// 显式验证收益递减：N=3→N=5 多两次回查、多等 400ms，残差理论只再降约 7.4 笔（300→8.1→0.73 的尾段）。
	if drop := res[2].ResidualCount - res[3].ResidualCount; drop > res[1].ResidualCount-res[2].ResidualCount {
		t.Errorf("N=3→N=5 下降 %d 笔，不应超过 N=1→N=3 的下降 %d 笔（收益递减）",
			drop, res[1].ResidualCount-res[2].ResidualCount)
	}
}
