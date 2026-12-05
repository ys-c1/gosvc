// Package batch 用内存账本模拟批量写入的两种提交边界：
//
//   - 逐条提交（PerRow）：每条自成一个提交边界，失败即退出循环；
//   - 整体事务（Atomic）：整批一个提交边界，失败按逆序补偿。
//
// 账本记录每次写与每次补偿，并维护一个虚拟时钟（1 次写或 1 次补偿 = 1 tick），
// 用来量化长事务的锁占用与回滚成本。本包只做模拟，不依赖真实数据库，
// 目的是给“残留 = 失败点之前的条数”“整体事务残留为 0”提供可执行证据。
package batch

import (
	"errors"
	"fmt"

	"gosvc/internal/tx"
)

// Mode 是提交边界。
type Mode string

const (
	PerRow Mode = "per-row"
	Atomic Mode = "atomic"
)

// String 返回中文名，报告里直接用。
func (m Mode) String() string {
	if m == PerRow {
		return "逐条"
	}
	return "整体"
}

// Table 是批次会写的表。
type Table string

const (
	Orders     Table = "orders"
	OrderItems Table = "order_items"
	Payments   Table = "payments"
	Inventory  Table = "inventory"
	AuditLog   Table = "audit_log"
)

var (
	// ReversibleTables 是有前像、可幂等逆写的表；补偿动作与它一一对应。
	ReversibleTables = []Table{Orders, OrderItems, Payments, Inventory}
	// WrittenTables 是批量会写的全部表：比可逆表多一张 append-only 审计表。
	WrittenTables = append(append([]Table{}, ReversibleTables...), AuditLog)
)

// Reversible 报告某张表是否可逆写。
func Reversible(t Table) bool {
	for _, x := range ReversibleTables {
		if x == t {
			return true
		}
	}
	return false
}

// Action 是一条补偿动作。
type Action struct {
	Table Table
	Kind  string
}

// Compensations 是补偿动作集合。
//
// 定义：可逆写表 = 有前像、可按 batch+row 幂等删除/回补的表。
// 集合与可逆写表一一对应，故 |Compensations| == |ReversibleTables|。
// audit_log 只能追加、不能删除，没有逆动作，因此不在集合里。
var Compensations = []Action{
	{Orders, "delete_by_batch_row"},
	{OrderItems, "delete_by_batch_row"},
	{Payments, "delete_by_batch_row"},
	{Inventory, "restock_increment"},
}

// ErrInjected 是注入的第 k 条失败，模拟校验/约束错误。
var ErrInjected = errors.New("注入失败：第 k 条校验不通过")

type record struct {
	batch string
	row   int
	table Table
	alive bool
}

// Store 是内存账本，clock 是虚拟时钟。
type Store struct {
	recs  []record
	clock int64
}

// NewStore 建账本。
func NewStore() *Store { return &Store{} }

// write 追加一条记录，耗时 1 tick。
func (s *Store) write(batch string, row int, t Table) {
	s.recs = append(s.recs, record{batch: batch, row: row, table: t, alive: true})
	s.clock++
}

// undo 按 batch+row+table 找到最近一条存活记录并置为已撤销，耗时 1 tick。
func (s *Store) undo(batch string, row int, t Table) error {
	for i := len(s.recs) - 1; i >= 0; i-- {
		r := &s.recs[i]
		if r.alive && r.batch == batch && r.row == row && r.table == t {
			r.alive = false
			s.clock++
			return nil
		}
	}
	return fmt.Errorf("补偿失败：%s/%d/%s 无前像", batch, row, t)
}

// Result 是一次批量运行的观测值。
type Result struct {
	Mode     Mode
	Batch    string
	Rows     int
	FailAt   int  // 1-based 失败点；0 表示不注入失败
	Failed   bool // 接口是否返回失败
	Residual int  // 残留批内行数（以 orders 表为主键，一行的写入存活即算残留）
	Records  int  // 残留记录总数（含审计表）
	ByTable  map[Table]int
	// RowStatus[row][table] ∈ {committed, compensated, unexecuted}，用于对账抽查。
	RowStatus map[int]map[Table]string
	MaxLock   int64 // 单次连续持锁的最长 tick 数
	TotalLock int64 // 全部持锁 tick 数之和
	UndoOps   int   // 补偿调用次数
	Writes    int   // 前向写次数（含审计，被撤销的也计入）
	Elapsed   int64
}

// ResidualTables 返回有残留的表集合（按 WrittenTables 顺序）。
func (r *Result) ResidualTables() []Table {
	var out []Table
	for _, t := range WrittenTables {
		if r.ByTable[t] > 0 {
			out = append(out, t)
		}
	}
	return out
}

// Run 跑一组批量。failAt 取 [1, rows]；越界视为不注入失败。
func Run(mode Mode, rows, failAt int) *Result {
	res := &Result{
		Mode: mode, Rows: rows, FailAt: failAt,
		ByTable:   map[Table]int{},
		RowStatus: map[int]map[Table]string{},
	}
	if failAt < 1 || failAt > rows {
		res.FailAt = 0
	}
	res.Batch = fmt.Sprintf("%s-%d-%d", mode, rows, res.FailAt)

	st := NewStore()
	switch mode {
	case PerRow:
		runPerRow(st, res)
	case Atomic:
		runAtomic(st, res)
	default:
		panic("batch: 未知提交模式 " + string(mode))
	}
	res.Elapsed = st.clock
	collect(st, res)
	return res
}

func runPerRow(st *Store, r *Result) {
	for row := 1; row <= r.Rows; row++ {
		start := st.clock
		if r.FailAt > 0 && row == r.FailAt {
			// 该条整体失败：本行一行不写，控制流直接退出，前面已提交的行不回滚。
			r.Failed = true
			break
		}
		for _, t := range ReversibleTables {
			st.write(r.Batch, row, t)
			r.Writes++
		}
		st.write(r.Batch, row, AuditLog)
		hold := st.clock - start
		r.TotalLock += hold
		if hold > r.MaxLock {
			r.MaxLock = hold
		}
	}
}

func runAtomic(st *Store, r *Result) {
	u := tx.New()
	for row := 1; row <= r.Rows; row++ {
		row := row
		u.Do(func() error {
			if r.FailAt > 0 && row == r.FailAt {
				return ErrInjected
			}
			for _, t := range ReversibleTables {
				st.write(r.Batch, row, t)
				r.Writes++
			}
			return nil
		}, func() error {
			for _, t := range ReversibleTables {
				if err := st.undo(r.Batch, row, t); err != nil {
					return err
				}
				r.UndoOps++
			}
			return nil
		})
	}

	start := st.clock
	err := u.Commit()
	// 提交与回滚都在持锁范围内：长事务的回滚也占锁。
	r.MaxLock = st.clock - start
	r.TotalLock = r.MaxLock
	r.Failed = err != nil

	if !r.Failed {
		// 审计表不可逆，必须放在事务提交之后写；失败路径不写。
		for row := 1; row <= r.Rows; row++ {
			st.write(r.Batch, row, AuditLog)
		}
	}
}

func collect(st *Store, r *Result) {
	for row := 1; row <= r.Rows; row++ {
		r.RowStatus[row] = map[Table]string{}
		for _, t := range WrittenTables {
			r.RowStatus[row][t] = "unexecuted"
		}
	}

	seen := map[int]bool{}
	for _, rec := range st.recs {
		if rec.batch != r.Batch {
			continue
		}
		if !rec.alive {
			r.RowStatus[rec.row][rec.table] = "compensated"
			continue
		}
		r.RowStatus[rec.row][rec.table] = "committed"
		r.ByTable[rec.table]++
		r.Records++
		if rec.table == Orders {
			seen[rec.row] = true
		}
	}
	r.Residual = len(seen)
}
