package batch

import (
	"fmt"
	"testing"
)

// 证明一：逐条提交时部分成功必然残留，残留量恰为失败点之前的条数。
func TestPerRowResidualEqualsRowsBeforeFailPoint(t *testing.T) {
	for _, rows := range []int{100, 2000} {
		for _, failAt := range []int{1, rows / 2, rows} {
			r := Run(PerRow, rows, failAt)
			if !r.Failed {
				t.Fatalf("rows=%d failAt=%d 接口应返回失败", rows, failAt)
			}
			want := failAt - 1
			if r.Residual != want {
				t.Fatalf("rows=%d failAt=%d 残留应为 %d，实为 %d", rows, failAt, want, r.Residual)
			}
			// 残留的每一行都必须来自失败点之前；失败点及之后一行都不能活。
			for row := 1; row <= rows; row++ {
				committed := r.RowStatus[row][Orders] == "committed"
				if row <= want && !committed {
					t.Fatalf("rows=%d failAt=%d 第 %d 行应残留却未残留", rows, failAt, row)
				}
				if row > want && committed {
					t.Fatalf("rows=%d failAt=%d 第 %d 行不应残留", rows, failAt, row)
				}
			}
			if r.UndoOps != 0 {
				t.Fatalf("逐条提交不应有任何补偿：got %d", r.UndoOps)
			}
		}
	}
}

// 证明二：整体事务原子——失败时残留为 0，且补偿次数 = 已写行数 × 可逆表数。
func TestAtomicResidualIsZero(t *testing.T) {
	for _, rows := range []int{100, 2000} {
		for _, failAt := range []int{1, rows / 2, rows} {
			r := Run(Atomic, rows, failAt)
			if !r.Failed {
				t.Fatalf("rows=%d failAt=%d 接口应返回失败", rows, failAt)
			}
			if r.Residual != 0 || r.Records != 0 {
				t.Fatalf("rows=%d failAt=%d 残留应为 0，实为 rows=%d records=%d",
					rows, failAt, r.Residual, r.Records)
			}
			written := failAt - 1
			wantUndo := written * len(ReversibleTables)
			if r.UndoOps != wantUndo {
				t.Fatalf("rows=%d failAt=%d 补偿次数应为 %d，实为 %d", rows, failAt, wantUndo, r.UndoOps)
			}
			if len(r.ResidualTables()) != 0 {
				t.Fatalf("失败路径不应写审计表，残留表=%v", r.ResidualTables())
			}
		}
	}
}

// 证明二（成本面）：整体事务单次持锁覆盖全部前向写 + 回滚，远大于逐条单行持锁；
// 回滚成本随失败点线性增长，且只撤销失败点之前的写。
func TestAtomicLockAndRollbackCost(t *testing.T) {
	const rows = 2000
	const failAt = 1000

	per := Run(PerRow, rows, failAt)
	atom := Run(Atomic, rows, failAt)

	// 逐条：单行一个提交边界，持锁 = 1 行 5 次写。
	perRowWrites := len(ReversibleTables) + 1
	if per.MaxLock != int64(perRowWrites) {
		t.Fatalf("逐条单次持锁应为 %d，实为 %d", perRowWrites, per.MaxLock)
	}
	// 整体：一次持锁覆盖失败点前的全部写（4 表 × (failAt-1) 行）+ 其全部逆写（4 表 × (failAt-1)）。
	want := int64(2 * len(ReversibleTables) * (failAt - 1))
	if atom.MaxLock != want {
		t.Fatalf("整体单次持锁应为 %d，实为 %d", want, atom.MaxLock)
	}
	if atom.MaxLock <= per.MaxLock {
		t.Fatalf("长事务持锁应显著大于逐条：atom=%d per=%d", atom.MaxLock, per.MaxLock)
	}
	if atom.UndoOps != (failAt-1)*len(ReversibleTables) {
		t.Fatalf("回滚成本应随失败点线性增长：got %d", atom.UndoOps)
	}
	// 失败点 +500，回滚成本恰好多 500 × 可逆表数（线性）。
	a := Run(Atomic, rows, 500)
	b := Run(Atomic, rows, 1000)
	if b.UndoOps-a.UndoOps != 500*len(ReversibleTables) {
		t.Fatalf("失败点 500→1000 回滚成本应线性增加 %d：%d vs %d",
			500*len(ReversibleTables), a.UndoOps, b.UndoOps)
	}
}

// 证明三：补偿动作集合的基数等于可逆写表数；每张可逆表恰有一个动作。
func TestCompensationSetEqualsReversibleTables(t *testing.T) {
	if len(Compensations) != len(ReversibleTables) {
		t.Fatalf("补偿集合大小 %d != 可逆写表数 %d", len(Compensations), len(ReversibleTables))
	}
	perTable := map[Table]int{}
	for _, a := range Compensations {
		if !Reversible(a.Table) {
			t.Fatalf("补偿动作指向不可逆表 %s", a.Table)
		}
		perTable[a.Table]++
	}
	for _, tbl := range ReversibleTables {
		if perTable[tbl] != 1 {
			t.Fatalf("表 %s 的动作数应为 1，实为 %d", tbl, perTable[tbl])
		}
	}
	if Reversible(AuditLog) {
		t.Fatalf("audit_log 只能追加，不应被判为可逆")
	}
}

// 对账抽查：四条批量的残留条数与逐表明细，残留必须有来源。
func TestReconciliationSpotCheck(t *testing.T) {
	type kase struct {
		rows, failAt int
	}
	cases := []kase{
		{100, 10},    // 小批量，靠前失败
		{100, 50},    // 示例批量 100，失败点取中间
		{2000, 1000}, // 示例批量 2000，失败点取中间
		{2000, 1990}, // 大批量，靠后失败
	}
	var lines []string
	for _, c := range cases {
		got := Run(PerRow, c.rows, c.failAt)
		want := c.failAt - 1
		if got.Residual != want {
			t.Fatalf("批量 %d 失败点 %d：残留 %d != 预期 %d", c.rows, c.failAt, got.Residual, want)
		}
		dev := float64(got.Residual) / float64(want) // 与理论值比，恒为 1
		if dev != 1 {
			t.Fatalf("批量 %d：残留占比偏差应为 0，实为 %v", c.rows, dev)
		}
		// 逐表残留：每张可逆表都恰有 want 条；审计表只能追加，
		// 逐条模式下每个已提交行都留 1 条，所以它同样是残留（不可补偿）。
		for _, tbl := range ReversibleTables {
			if got.ByTable[tbl] != want {
				t.Fatalf("批量 %d：表 %s 残留 %d != %d", c.rows, tbl, got.ByTable[tbl], want)
			}
		}
		if got.ByTable[AuditLog] != want {
			t.Fatalf("批量 %d：审计表残留 %d != %d（不可逆，必然残留）",
				c.rows, got.ByTable[AuditLog], want)
		}
		if got.Records != want*len(WrittenTables) {
			t.Fatalf("批量 %d：残留记录总数 %d != %d",
				c.rows, got.Records, want*len(WrittenTables))
		}
		lines = append(lines, fmt.Sprintf("逐条 批量=%d 失败点=%d 残留=%d行/%d条 占比=%.0f%% 残留表=%v(含不可逆 audit_log)",
			c.rows, c.failAt, got.Residual, got.Records,
			100*float64(got.Residual)/float64(c.rows), got.ResidualTables()))

		gotA := Run(Atomic, c.rows, c.failAt)
		if gotA.Residual != 0 {
			t.Fatalf("批量 %d 整体事务残留应为 0，实为 %d", c.rows, gotA.Residual)
		}
		lines = append(lines, fmt.Sprintf("整体 批量=%d 失败点=%d 残留=0 占比=0%% 补偿=%d",
			c.rows, c.failAt, gotA.UndoOps))
	}
	for _, l := range lines {
		t.Log(l)
	}
}

// 证明一（穷举）：对 100 与 2000 两组批量，逐一取每个失败点，
// 逐条提交的残留恒等于失败点之前的条数，无一例外。
func TestPerRowResidualExhaustive(t *testing.T) {
	for _, rows := range []int{100, 2000} {
		for failAt := 1; failAt <= rows; failAt++ {
			r := Run(PerRow, rows, failAt)
			if r.Residual != failAt-1 {
				t.Fatalf("rows=%d failAt=%d 残留=%d，应为 %d", rows, failAt, r.Residual, failAt-1)
			}
		}
	}
}

// 证明二（穷举）：整体事务在任意失败点残留均为 0。
func TestAtomicResidualExhaustive(t *testing.T) {
	// 100 条穷举全部失败点；2000 条按步长抽样（每点都要重建 2000 步，穷举代价 O(n²)）。
	for failAt := 1; failAt <= 100; failAt++ {
		if r := Run(Atomic, 100, failAt); r.Residual != 0 || r.Records != 0 {
			t.Fatalf("rows=100 failAt=%d 整体事务残留=%d/%d，应为 0", failAt, r.Residual, r.Records)
		}
	}
	for failAt := 1; failAt <= 2000; failAt += 97 {
		if r := Run(Atomic, 2000, failAt); r.Residual != 0 || r.Records != 0 {
			t.Fatalf("rows=2000 failAt=%d 整体事务残留=%d/%d，应为 0", failAt, r.Residual, r.Records)
		}
	}
}
