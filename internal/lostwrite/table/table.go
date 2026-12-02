// Package table 用进程内带锁的行存储模拟 SQL 行更新语义。
//
// 两种更新对应两条真实 SQL：
//
//	不带版本：UPDATE t SET value=? WHERE id=?            （盲写，永远成功）
//	带版本：  UPDATE t SET value=?, version=version+1
//	          WHERE id=? AND version=?                    （版本不符则 0 行受影响 → 冲突）
//
// 每次读/写尝试都生成一条 Op 记录，模拟操作日志，供事后逐条核对。
package table

import (
	"math/rand"
	"sync"
	"time"
)

// Cost 是模拟的单次存储 IO 耗时区间，取区间内随机值，贴近真实抖动。
type Cost struct {
	ReadMin  time.Duration
	ReadMax  time.Duration
	WriteMin time.Duration
	WriteMax time.Duration
}

// DefaultCost 是实验默认耗时：写约 1ms、读约 0.2ms。
func DefaultCost() Cost {
	return Cost{
		ReadMin:  150 * time.Microsecond,
		ReadMax:  300 * time.Microsecond,
		WriteMin: 800 * time.Microsecond,
		WriteMax: 1400 * time.Microsecond,
	}
}

// ZeroCost 把 IO 耗时归零，供单元测试使用。
func ZeroCost() Cost { return Cost{} }

func (c Cost) read(rng *rand.Rand, rngMu *sync.Mutex) time.Duration {
	if c.ReadMax == c.ReadMin {
		return c.ReadMin
	}
	rngMu.Lock()
	d := c.ReadMin + time.Duration(rng.Int63n(int64(c.ReadMax-c.ReadMin)+1))
	rngMu.Unlock()
	return d
}

func (c Cost) write(rng *rand.Rand, rngMu *sync.Mutex) time.Duration {
	if c.WriteMax == c.WriteMin {
		return c.WriteMin
	}
	rngMu.Lock()
	d := c.WriteMin + time.Duration(rng.Int63n(int64(c.WriteMax-c.WriteMin)+1))
	rngMu.Unlock()
	return d
}

// Row 是一行商品数据，Version 即乐观锁版本号。
type Row struct {
	ID       string
	Version  int64
	Value    string
	Operator string // 最后写入者，用来回答“谁改的”
}

func (r Row) snapshot() Row { return r }

// Op 是一次读或写尝试的操作日志记录，一条记录对应一次存储调用。
type Op struct {
	Table         string `json:"table"`
	Concurrency   int    `json:"concurrency"`
	Round         int    `json:"round"`
	TxnID         int    `json:"txn_id"`
	Attempt       int    `json:"attempt"`
	Protocol      string `json:"protocol"` // no_version | versioned | insert
	OpType        string `json:"op_type"`  // read | update | insert
	BaseVersion   int64  `json:"base_version"`
	CommitVersion int64  `json:"commit_version"` // 提交后该行版本；读/冲突时为 -1
	Operator      string `json:"operator"`
	Value         string `json:"value"`
	Outcome       string `json:"outcome"` // read | committed | conflict
	Lost          bool   `json:"lost"`    // 本次提交是否覆盖了别人已提交的写（丢写）
	LatencyUS     int64  `json:"latency_us"`
	Seq           int64  `json:"seq"` // 存储侧全局提交序号
}

// Table 是一张带行锁的表。
type Table struct {
	Name      string
	Versioned bool // 表结构里是否带 version 列（决定能否做乐观锁）
	cost      Cost

	mu    sync.Mutex // 保护 rows、log、seq
	rngMu sync.Mutex // 单独保护 rng：抖动采样发生在行锁之外
	rng   *rand.Rand
	rows  map[string]*Row
	log   []Op
	seq   int64
}

// New 建表，seed 固定随机序列以保证实验可复现。
func New(name string, versioned bool, cost Cost, seed int64) *Table {
	return &Table{
		Name:      name,
		Versioned: versioned,
		cost:      cost,
		rng:       rand.New(rand.NewSource(seed)),
		rows:      map[string]*Row{},
	}
}

// Reset 把指定行重置为初始版本并清空日志与提交序号。
// 一轮并发实验从 Reset 开始，日志只属于本轮；跨轮/跨并发度的旧记录
// 不允许残留，否则分析器会把历史提交重复计入新一轮。
func (t *Table) Reset(id string, version int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rows[id] = &Row{ID: id, Version: version, Value: "init", Operator: "seed"}
	t.log = nil
	t.seq = 0
}

// Snapshot 返回一行当前内容的副本。
func (t *Table) Snapshot(id string) (Row, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.rows[id]
	if !ok {
		return Row{}, false
	}
	return r.snapshot(), true
}

// Len 返回行数。
func (t *Table) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.rows)
}

// Log 返回操作日志副本。
func (t *Table) Log() []Op {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Op, len(t.log))
	copy(out, t.log)
	return out
}

// Read 模拟 SELECT ... WHERE id=?，返回行版本与内容。
func (t *Table) Read(id string, concurrency, round, txnID, attempt int, protocol string) (Row, Op) {
	start := time.Now()
	delay := t.cost.read(t.rng, &t.rngMu)
	time.Sleep(delay)

	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.rows[id]
	var base int64 = -1
	val, op := "", ""
	if ok {
		base = r.Version
		val = r.Value
		op = r.Operator
	}
	rec := Op{
		Table: t.Name, Concurrency: concurrency, Round: round, TxnID: txnID,
		Attempt: attempt, Protocol: protocol, OpType: "read",
		BaseVersion: base, CommitVersion: -1, Operator: op, Value: val,
		Outcome: "read", LatencyUS: time.Since(start).Microseconds(),
	}
	t.log = append(t.log, rec)
	if !ok {
		return Row{}, rec
	}
	return r.snapshot(), rec
}

// Update 模拟一次按主键的更新。
//
// readBase 是本事务 SELECT 时读到的行版本，仅用于丢写判定与日志留痕。
// checkVersion 为 true 时带版本谓词：行当前版本与 readBase 不符即返回冲突，
// 0 行受影响，不改数据，对应 UPDATE ... WHERE id=? AND version=?。
// checkVersion 为 false 时为盲写：无论版本如何都覆盖提交，
// 对应 UPDATE ... WHERE id=?，但若 readBase 落后于当前版本则标记为丢写。
func (t *Table) Update(id string, readBase int64, checkVersion bool, value, operator string,
	concurrency, round, txnID, attempt int, protocol string) (Op, error) {

	start := time.Now()
	time.Sleep(t.cost.write(t.rng, &t.rngMu))

	t.mu.Lock()
	defer t.mu.Unlock()

	r, ok := t.rows[id]
	rec := Op{
		Table: t.Name, Concurrency: concurrency, Round: round, TxnID: txnID,
		Attempt: attempt, Protocol: protocol, OpType: "update",
		BaseVersion: readBase, Operator: operator, Value: value,
		CommitVersion: -1,
	}
	if !ok {
		rec.LatencyUS = time.Since(start).Microseconds()
		t.log = append(t.log, rec)
		return rec, ErrNoRow
	}

	if checkVersion && r.Version != readBase {
		// WHERE id=? AND version=? 匹配 0 行：乐观锁挡住了一次陈旧写。
		rec.Outcome = "conflict"
		rec.LatencyUS = time.Since(start).Microseconds()
		t.log = append(t.log, rec)
		return rec, ErrConflict
	}

	// 丢写判定：本事务读到的版本已落后于行当前版本，
	// 说明 readBase 与当前版本之间已有他人提交，被本次盲写覆盖。
	// 首个提交者 readBase == r.Version，不算丢写。
	lost := readBase < r.Version
	r.Version++
	r.Value = value
	r.Operator = operator
	t.seq++
	rec.CommitVersion = r.Version
	rec.Outcome = "committed"
	rec.Lost = lost
	rec.Seq = t.seq
	rec.LatencyUS = time.Since(start).Microseconds()
	t.log = append(t.log, rec)
	return rec, nil
}

// Insert 模拟只追加写入（操作日志表）：每次生成新行，互不覆盖。
func (t *Table) Insert(operator, value string, concurrency, round, txnID int) Op {
	start := time.Now()
	time.Sleep(t.cost.write(t.rng, &t.rngMu))

	t.mu.Lock()
	defer t.mu.Unlock()
	id := len(t.rows) + 1
	t.seq++
	rec := Op{
		Table: t.Name, Concurrency: concurrency, Round: round, TxnID: txnID,
		Attempt: 1, Protocol: "insert", OpType: "insert",
		BaseVersion: -1, CommitVersion: int64(id), Operator: operator, Value: value,
		Outcome: "committed", LatencyUS: time.Since(start).Microseconds(), Seq: t.seq,
	}
	t.rows[intKey(id)] = &Row{ID: intKey(id), Version: 1, Value: value, Operator: operator}
	t.log = append(t.log, rec)
	return rec
}

func intKey(n int) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = digits[n%10]
		n /= 10
	}
	return string(b[i:])
}
