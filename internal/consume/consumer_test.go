package consume

import (
	"fmt"
	"math/rand"
	"testing"
	"time"
)

// 题目口径：一万条消息、失败率 1% 与 20%。
const scaleN = 10_000

func failSeq(seq ...bool) func(int) bool {
	return func(attempt int) bool {
		if attempt-1 < len(seq) {
			return seq[attempt-1]
		}
		return false // 序列用尽后视为成功（脚本化走查）
	}
}

func TestCommitTimingSetEqualsPhaseBoundaries(t *testing.T) {
	if len(CommitTimingSet) != len(PhaseBoundaries) {
		t.Fatalf("提交时机集合基数 %d != 处理阶段边界数 %d",
			len(CommitTimingSet), len(PhaseBoundaries))
	}
	if len(CommitTimingSet) != 4 {
		t.Fatalf("3 步处理阶段应有 4 个边界/时机，实为 %d", len(CommitTimingSet))
	}
	for _, tm := range CommitTimingSet {
		if tm.Index < 0 || tm.Index >= len(PhaseBoundaries) || tm.Boundary != PhaseBoundaries[tm.Index] {
			t.Fatalf("时机 %s 未与边界序号 %d 一一对应", tm.ID, tm.Index)
		}
	}
	var strict []TimingID
	var cond []TimingID
	for _, tm := range CommitTimingSet {
		switch tm.Verdict {
		case "SAFE_NO_LOSS":
			strict = append(strict, tm.ID)
		case "CONDITIONAL":
			cond = append(cond, tm.ID)
		}
	}
	if len(strict) != 1 || strict[0] != T3 {
		t.Fatalf("严格不丢时机应只有 T3，实为 %v", strict)
	}
	if len(cond) != 1 || cond[0] != T2 {
		t.Fatalf("条件可接受时机应只有 T2，实为 %v", cond)
	}
}

func TestBoundaryMatrixTheorem(t *testing.T) {
	// 证明一/二的纯函数矩阵：T_j 的提交先于 S_k 故障 <=> j < k。
	want := map[TimingID][]bool{
		T0: {true, true, true},    // j=0：任何步故障前都已在 B0 提交
		T1: {false, true, true},   // j=1：S1 故障时 B1 未到；S2/S3 故障时已提交
		T2: {false, false, true},  // j=2：S1/S2 故障时 B2 未到；S3 故障时账单边界已提交
		T3: {false, false, false}, // j=3：任何步故障都到不了 B3 -> 位点未提交 -> 重投不丢
	}
	for _, tm := range CommitTimingSet {
		for step := 1; step <= 3; step++ {
			got := CommittedBeforeFault(tm.ID, step)
			if got != want[tm.ID][step-1] {
				t.Errorf("%s 故障于 S%d：committedBeforeFault=%v，期望 %v",
					tm.ID, step, got, want[tm.ID][step-1])
			}
		}
	}
}

func TestEarlyCommitFailureLosesProcessing(t *testing.T) {
	// G1/G2 canonical 构型：T0 先提交，首次尝试 S3 失败，无重试层。
	c := NewConsumer(time.Hour)
	res := c.RunMessage("BILL-000044", 791, Config{
		RunID: "G1", Timing: T0, FailAt: failSeq(true),
	})
	if !res.Lost {
		t.Fatal("先提交且失败、无重试：处理应判定为丢失")
	}
	if res.Attempts != 1 || res.Rollbacks != 1 {
		t.Fatalf("应 1 次尝试 1 次回滚，实 attempts=%d R=%d", res.Attempts, res.Rollbacks)
	}
	if res.BillRows != 1 || res.Duplicates != 0 {
		t.Fatalf("raw append-only 账单应只 1 行且无重复，实 rows=%d dup=%d",
			res.BillRows, res.Duplicates)
	}
	b, ok := c.Offsets.CommittedBoundary("BILL-000044")
	if !ok || b != B0 {
		t.Fatalf("位点应已在 B0 持久提交，实 boundary=%q ok=%v", b, ok)
	}
	if c.Offsets.RedeliverAfterRestart("BILL-000044") {
		t.Fatal("位点已提交：重启后流不应重投 -> 处理丢失")
	}
	if len(c.Logs) != 1 || c.Logs[0].RollbackID != "RB-G1-BILL-000044-a1" {
		t.Fatalf("消费日志应有 1 条失败尝试且带回滚 ID，实 %+v", c.Logs)
	}
}

func TestLateCommitRawDuplicatesEqualRollbacks(t *testing.T) {
	// W2 脚本序列 [fail, fail, ok]：两次回滚 -> 三条同键账单 -> D == R == 2。
	c := NewConsumer(time.Hour)
	res := c.RunMessage("BILL-W2", 113, Config{
		RunID: "G4", Timing: T3, FailAt: failSeq(true, true, false),
	})
	if res.Lost {
		t.Fatal("T3 重试至成功不应丢处理")
	}
	if res.Attempts != 3 || res.Rollbacks != 2 {
		t.Fatalf("应 3 次尝试 2 次回滚，实 attempts=%d R=%d", res.Attempts, res.Rollbacks)
	}
	if res.BillRows != 3 {
		t.Fatalf("raw 每次尝试追加一条账单，应 3 行，实 %d", res.BillRows)
	}
	if res.Duplicates != 2 || c.Ledger.DuplicateRows() != 2 {
		t.Fatalf("重复条数应等于回滚次数 2，实 resDup=%d ledgerDup=%d",
			res.Duplicates, c.Ledger.DuplicateRows())
	}
	if b, ok := c.Offsets.CommittedBoundary("BILL-W2"); !ok || b != B3 {
		t.Fatalf("成功后才应在 B3 提交，实 %q ok=%v", b, ok)
	}
	// 失败尝试的日志必须标注位点未提交、重投原因
	for _, rec := range res.AttemptLog[:2] {
		if rec.Outcome != "failed" || rec.CommitBoundary != "" ||
			rec.RedeliverReason != "offset_uncommitted" {
			t.Fatalf("失败尝试日志字段错误：%+v", rec)
		}
	}
	// 对照 W1 [fail, ok]
	c2 := NewConsumer(time.Hour)
	r1 := c2.RunMessage("BILL-W1", 100, Config{RunID: "G3", Timing: T3, FailAt: failSeq(true, false)})
	if r1.Rollbacks != 1 || r1.BillRows != 2 || r1.Duplicates != 1 {
		t.Fatalf("W1 恒等式 D=R=1 不成立：R=%d rows=%d dup=%d",
			r1.Rollbacks, r1.BillRows, r1.Duplicates)
	}
}

func TestLateCommitIdempotentZeroDuplicates(t *testing.T) {
	// 同一 [fail, fail, ok] 序列叠加 idem.Store：重复消费仍发生（3 次投递、2 次回滚、
	// 2 次幂等命中），但账单只有 1 行、重复 0。
	c := NewConsumer(time.Hour)
	res := c.RunMessage("BILL-IDEM", 791, Config{
		RunID: "ID2", Timing: T3, Idempotent: true,
		FailAt: failSeq(true, true, false),
	})
	if res.Lost {
		t.Fatal("幂等构型不应丢处理")
	}
	if res.Attempts != 3 || res.Rollbacks != 2 {
		t.Fatalf("投递/回滚次数应不变：attempts=%d R=%d", res.Attempts, res.Rollbacks)
	}
	if res.IdemHits != 2 {
		t.Fatalf("幂等命中应等于回滚次数 2，实 %d", res.IdemHits)
	}
	if res.BillRows != 1 || c.Ledger.DuplicateRows() != 0 {
		t.Fatalf("幂等后账单应 1 行 0 重复，实 rows=%d dup=%d",
			res.BillRows, c.Ledger.DuplicateRows())
	}
}

func TestEarlyCommitWithInprocRedriveReproducesIncident(t *testing.T) {
	// 事故完整构型 I2：T0 位点在 B0 已提交一次，消费者进程内回滚-重驱继续重试。
	// 记账与 T3 同构：D == R；但位点层重启仍不会重投（进程崩溃在重试间隙即丢）。
	c := NewConsumer(time.Hour)
	res := c.RunMessage("BILL-INC", 500, Config{
		RunID: "I2", Timing: T0, RetryAfterRollback: true,
		FailAt: failSeq(true, false),
	})
	if res.Lost {
		t.Fatal("进程内重驱最终成功，本条消息不应标记 Lost")
	}
	if res.Attempts != 2 || res.Rollbacks != 1 || res.Duplicates != 1 {
		t.Fatalf("事故复现应 D==R==1：attempts=%d R=%d dup=%d",
			res.Attempts, res.Rollbacks, res.Duplicates)
	}
	if b, ok := c.Offsets.CommittedBoundary("BILL-INC"); !ok || b != B0 {
		t.Fatalf("T0 位点应停在 B0，实 %q ok=%v", b, ok)
	}
	if c.Offsets.RedeliverAfterRestart("BILL-INC") {
		t.Fatal("已提交 B0：broker/流层重启不重投；仅靠进程内重试，崩溃即丢")
	}
	if res.AttemptLog[0].RedeliverReason != "inproc_rollback_redrive" {
		t.Fatalf("重投来源应为进程内回滚重驱，实 %q", res.AttemptLog[0].RedeliverReason)
	}
}

// TestTenThousandGroupsIdentityInvariants 在 Go 内以 10000 条规模复算四组不变量。
// 随机流按消息固定种子（与 Python 实验室同种子思想、独立 PRNG 实现，故绝对计数不同，
// 但恒等式必须逐组成立）。
func TestTenThousandGroupsIdentityInvariants(t *testing.T) {
	cases := []struct {
		id         string
		timing     TimingID
		p          float64
		retryT0    bool
		wantRRange [2]int // 宽松量级 sanity
	}{
		{"G1", T0, 0.01, false, [2]int{50, 170}},
		{"G2", T0, 0.20, false, [2]int{1700, 2300}},
		{"G3", T3, 0.01, false, [2]int{50, 220}},
		{"G4", T3, 0.20, false, [2]int{2100, 3100}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.id, func(t *testing.T) {
			c := NewConsumer(time.Hour)
			var totalR, totalAttempts, totalDup, totalLost int
			for i := 0; i < scaleN; i++ {
				rng := rand.New(rand.NewSource(20261203 + int64(i)))
				key := fmt.Sprintf("BILL-%06d", i+1)
				amount := 100 + (i*37)%900
				res := c.RunMessage(key, amount, Config{
					RunID: tc.id, Timing: tc.timing, RetryAfterRollback: tc.retryT0,
					FailAt: func(attempt int) bool { return rng.Float64() < tc.p },
				})
				totalR += res.Rollbacks
				totalAttempts += res.Attempts
				if res.BillRows > 1 {
					totalDup += res.BillRows - 1 // raw 口径：每条消息首行之外皆重复
				}
				if res.Lost {
					totalLost++
				}
			}
			ledgerDup := c.Ledger.DuplicateRows()
			if totalR < tc.wantRRange[0] || totalR > tc.wantRRange[1] {
				t.Fatalf("%s R=%d 超出量级预期 %v", tc.id, totalR, tc.wantRRange)
			}
			switch tc.timing {
			case T0:
				if totalLost != totalR {
					t.Fatalf("%s 先提交组：丢失 %d != 回滚 %d", tc.id, totalLost, totalR)
				}
				if totalDup != 0 || ledgerDup != 0 || totalAttempts != scaleN {
					t.Fatalf("%s 先提交组应无重复且每消息一次投递：dup=%d ledgerDup=%d attempts=%d",
						tc.id, totalDup, ledgerDup, totalAttempts)
				}
				for i := 0; i < scaleN; i++ {
					key := fmt.Sprintf("BILL-%06d", i+1)
					if b, ok := c.Offsets.CommittedBoundary(key); !ok || b != B0 {
						t.Fatalf("%s %s 位点应在 B0", tc.id, key)
					}
				}
			case T3:
				if totalLost != 0 {
					t.Fatalf("%s 后提交组不应有丢失，实 %d", tc.id, totalLost)
				}
				if totalDup != totalR || ledgerDup != totalR {
					t.Fatalf("%s 后提交 raw 组：D=%d ledgerD=%d 应等于 R=%d",
						tc.id, totalDup, ledgerDup, totalR)
				}
				if totalAttempts != scaleN+totalR {
					t.Fatalf("%s 投递次数 %d 应等于 N+R=%d", tc.id, totalAttempts, scaleN+totalR)
				}
				for i := 0; i < scaleN; i++ {
					key := fmt.Sprintf("BILL-%06d", i+1)
					if b, ok := c.Offsets.CommittedBoundary(key); !ok || b != B3 {
						t.Fatalf("%s %s 位点应在 B3", tc.id, key)
					}
				}
			}
			t.Logf("%s p=%.2f R=%d attempts=%d D=%d L=%d",
				tc.id, tc.p, totalR, totalAttempts, ledgerDup, totalLost)
		})
	}
}
