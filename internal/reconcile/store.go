// Package reconcile 用带提交序号（CSN）的多版本订单存储，
// 精确建模 READ COMMITTED（读已提交）与 REPEATABLE READ（可重复读）
// 两种快照读语义，用于验证：
//
//	列表（事务外自动提交读）与导出（事务内读）看到的快照不同时，
//	两边总数之差恰好等于两个快照之间已提交的订单笔数。
//
// 本包只使用 Go 标准库，既可被 `go test` 重复执行，也可由
// `cmd/reconcile` 生成 artifacts/ 下的 JSON/CSV/Markdown 证据。
package reconcile

import (
	"sync"
	"time"
)

// Isolation 表示本实验涉及的两种 SQL 隔离级别（只建模快照读行为）。
type Isolation string

const (
	// ReadCommitted 读已提交：每条语句（每个读）都获取最新已提交快照。
	ReadCommitted Isolation = "READ COMMITTED"
	// RepeatableRead 可重复读：事务内首次读时钉住一个快照，之后所有读
	// 都看到同一快照（PostgreSQL / InnoDB 的 RR 快照读语义）。
	RepeatableRead Isolation = "REPEATABLE READ"
)

// 隔离级别在报告中的简短标签。
func (i Isolation) Short() string {
	switch i {
	case ReadCommitted:
		return "RC"
	case RepeatableRead:
		return "RR"
	default:
		return string(i)
	}
}

// Order 是 orders 表中参与对账的列。本场景只有 INSERT（别人下单），
// 每行在提交时定版，不做 UPDATE/DELETE。
type Order struct {
	ID        int64     `json:"id"`
	CSN       int64     `json:"csn"`        // 提交序号：该版本对所有 CSN>=CSN 的快照可见
	CreatedAt time.Time `json:"created_at"` // 提交时刻（墙上时钟）
	Amount    int64     `json:"amount_cents"`
}

// Commit 是追加式提交日志（对账台账）的一条记录。真实系统中对应
// 事务提交日志 / binlog / 订单创建流水。
type Commit struct {
	CSN         int64     `json:"csn"`
	OrderID     int64     `json:"order_id"`
	CommittedAt time.Time `json:"committed_at"`
}

// Snapshot 是一个一致性快照：所有 CSN <= CSN 的已提交订单可见。
type Snapshot struct {
	CSN int64 `json:"csn"`
}

// Store 是单表 orders 的 MVCC 模拟存储。提交点由互斥锁串行化，
// 因此 CSN 的顺序就是全局提交顺序，与真实数据库提交日志一致。
type Store struct {
	mu      sync.Mutex
	orders  []Order
	byID    map[int64]Order
	log     []Commit
	nextID  int64
	nextCSN int64
}

// SeedOrders 是每组实验开始前已经存在的订单基数。
const SeedOrders = 200

// NewStore 建一个含 seed 笔历史订单的存储，历史订单 CSN 为 1..seed。
func NewStore(seed int) *Store {
	s := &Store{byID: make(map[int64]Order)}
	base := time.Date(2026, 12, 1, 20, 0, 0, 0, time.Local)
	for i := 1; i <= seed; i++ {
		o := Order{
			ID:        int64(i),
			CSN:       int64(i),
			CreatedAt: base.Add(time.Duration(i) * time.Second),
			Amount:    int64(1000 + (i%50)*100),
		}
		s.orders = append(s.orders, o)
		s.byID[o.ID] = o
		s.log = append(s.log, Commit{CSN: o.CSN, OrderID: o.ID, CommittedAt: o.CreatedAt})
		s.nextID = o.ID
		s.nextCSN = o.CSN
	}
	return s
}

// InsertAndCommit 模拟一笔下单并提交，返回台账条目。
func (s *Store) InsertAndCommit(amount int64) Commit {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	s.nextCSN++
	now := time.Now()
	o := Order{ID: s.nextID, CSN: s.nextCSN, CreatedAt: now, Amount: amount}
	s.orders = append(s.orders, o)
	s.byID[o.ID] = o
	c := Commit{CSN: s.nextCSN, OrderID: o.ID, CommittedAt: now}
	s.log = append(s.log, c)
	return c
}

// LatestSnapshot 返回当前最新已提交快照（RC 下每条语句调用一次）。
func (s *Store) LatestSnapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Snapshot{CSN: s.nextCSN}
}

// Count 返回快照 snap 下的订单总数。
func (s *Store) Count(snap Snapshot) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, o := range s.orders {
		if o.CSN <= snap.CSN {
			n++
		}
	}
	return n
}

// Page 返回快照 snap 下第 page 页、每页 size 条的订单（按 ID/提交序）。
// page 从 1 开始；第 2 页即 OFFSET size。
func (s *Store) Page(snap Snapshot, page, size int) []Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	visible := make([]Order, 0, len(s.orders))
	for _, o := range s.orders {
		if o.CSN <= snap.CSN {
			visible = append(visible, o)
		}
	}
	start := (page - 1) * size
	if start >= len(visible) {
		return []Order{}
	}
	end := start + size
	if end > len(visible) {
		end = len(visible)
	}
	return append([]Order(nil), visible[start:end]...)
}

// AllIDs 返回快照 snap 下全部订单 ID（导出明细行）。
func (s *Store) AllIDs(snap Snapshot) []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]int64, 0, len(s.orders))
	for _, o := range s.orders {
		if o.CSN <= snap.CSN {
			ids = append(ids, o.ID)
		}
	}
	return ids
}

// CommitsBetween 返回提交日志中 CSN 落在 (lo, hi] 的笔数。
// 这是对账时用来核对"两个快照之间到底提交了几笔"的权威记录。
func (s *Store) CommitsBetween(lo, hi int64) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, c := range s.log {
		if c.CSN > lo && c.CSN <= hi {
			n++
		}
	}
	return n
}

// Ledger 返回提交日志的副本（对账记录原文）。
func (s *Store) Ledger() []Commit {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Commit(nil), s.log...)
}

// Tx 是一个读事务。RR 在首次读时钉住快照；RC 每次读都取最新快照，
// 与真实数据库中"RC 事务内每条语句使用新快照"的行为一致。
type Tx struct {
	store  *Store
	iso    Isolation
	pinned *Snapshot
}

// Begin 在指定隔离级别下开启读事务。
func (s *Store) Begin(iso Isolation) *Tx {
	return &Tx{store: s, iso: iso}
}

// Snapshot 返回本次读应使用的快照。
func (t *Tx) Snapshot() Snapshot {
	if t.iso == RepeatableRead {
		if t.pinned == nil {
			sn := t.store.LatestSnapshot()
			t.pinned = &sn
		}
		return *t.pinned
	}
	return t.store.LatestSnapshot()
}

// Count 在事务快照下计数。
func (t *Tx) Count() (int64, Snapshot) {
	sn := t.Snapshot()
	return t.store.Count(sn), sn
}

// Page 在事务快照下取分页。
func (t *Tx) Page(page, size int) ([]Order, Snapshot) {
	sn := t.Snapshot()
	return t.store.Page(sn, page, size), sn
}

// AllIDs 在事务快照下取全部 ID。
func (t *Tx) AllIDs() ([]int64, Snapshot) {
	sn := t.Snapshot()
	return t.store.AllIDs(sn), sn
}
