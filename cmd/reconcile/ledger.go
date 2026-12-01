package main

import (
	"sync"
	"time"
)

// LedgerRec 是一条业务侧对账记录：业务每执行一步就落一条。
// 它与“返回给调用方的响应记录”分开记账，用于核对幂等是否成立。
type LedgerRec struct {
	Seq     int64  `json:"seq"`
	Impl    string `json:"impl"`
	Level   int    `json:"concurrency"`
	Round   int    `json:"round"`
	Key     string `json:"key"`
	Attempt int    `json:"attempt"`
	Step    string `json:"step"` // reserve=业务第一步；settle=业务第二步；compensate=补偿
	Note    string `json:"note,omitempty"`
	At      string `json:"at"`
}

// Ledger 是并发安全的业务台账（对账记录的权威来源）。
type Ledger struct {
	mu   sync.Mutex
	seq  int64
	recs []LedgerRec
}

func NewLedger() *Ledger { return &Ledger{} }

// Add 追加一条记录并返回其序号。
func (l *Ledger) Add(rec LedgerRec) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	rec.Seq = l.seq
	rec.At = time.Now().Format(time.RFC3339Nano)
	l.recs = append(l.recs, rec)
	return rec.Seq
}

// Snapshot 返回记录副本。
func (l *Ledger) Snapshot() []LedgerRec {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]LedgerRec, len(l.recs))
	copy(out, l.recs)
	return out
}

// Count 统计满足标签与步骤的记录数。
func (l *Ledger) Count(impl string, level int, step string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.recs {
		if r.Impl == impl && r.Level == level && r.Step == step {
			n++
		}
	}
	return n
}

// CountStepByKey 统计某个具体键（某轮）的某步骤数。
func (l *Ledger) CountStepByKey(key, step string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.recs {
		if r.Key == key && r.Step == step {
			n++
		}
	}
	return n
}
