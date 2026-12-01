// Package ledger 模拟账户账面与流水：
// 扣款先改账面再写流水，退款先写流水再改账面（后者可能在流水落账后、
// 账面更新前故障），并提供账面与流水的核对入口与故障注入。
package ledger

import (
	"fmt"
	"sync"
)

// Entry 是一条流水，Amount 带符号：扣款为负，退款为正。
type Entry struct {
	Account string
	Ref     string
	Kind    string
	Amount  int
}

// Fault 控制退款补偿的故障行为，nil 表示永不故障。
// Fail 由调用方在"每次补偿尝试"开始时调用一次，保证每次尝试恰好一次判定。
type Fault struct {
	mu     sync.Mutex
	firstK int     // NewFaultFirstK：前 K 次尝试失败，之后成功
	prob   float64 // NewFaultProb：每次尝试独立以概率 prob 失败
	rng    func() float64
	calls  int
}

// NewFaultFirstK 前 k 次补偿尝试失败，之后恢复。
func NewFaultFirstK(k int) *Fault { return &Fault{firstK: k} }

// NewFaultProb 每次补偿尝试以独立概率 p 失败，rng 用于注入确定性随机源。
func NewFaultProb(p float64, rng func() float64) *Fault {
	return &Fault{prob: p, rng: rng}
}

// Calls 返回 Fail 被调用的次数（即补偿尝试总数）。
func (f *Fault) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// Fail 判定当前这次补偿尝试是否失败。
func (f *Fault) Fail() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.prob > 0 {
		return f.rng() < f.prob
	}
	if f.firstK > 0 {
		f.firstK--
		return true
	}
	return false
}

// Ledger 是一套账面余额加流水账。
type Ledger struct {
	mu      sync.Mutex
	opening map[string]int
	balance map[string]int
	journal []Entry
	fault   *Fault
}

// New 建账，fault 可为 nil。
func New(fault *Fault) *Ledger {
	return &Ledger{
		opening: map[string]int{},
		balance: map[string]int{},
		fault:   fault,
	}
}

// OpenAccount 开户并设期初余额。
func (l *Ledger) OpenAccount(acct string, opening int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.opening[acct] = opening
	l.balance[acct] = opening
}

// Debit 扣款：账面扣减并写扣款流水。
func (l *Ledger) Debit(acct string, amt int, ref string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.opening[acct]; !ok {
		return fmt.Errorf("未知账户 %s", acct)
	}
	l.balance[acct] -= amt
	l.journal = append(l.journal, Entry{Account: acct, Ref: ref, Kind: "debit", Amount: -amt})
	return nil
}

// Refund 退款补偿：先写退款流水，再更新账面。
// fail=true 模拟本次尝试在流水已写、账面未动之时故障，账面与流水必然对不上。
// 同一 ref 重试时走幂等分支：流水不重复写，只把缺失的账面补齐。
// 一次调用恰好代表一次补偿尝试，故障由调用方通过 fail 注入，保证每次尝试只判一次。
func (l *Ledger) Refund(acct string, amt int, ref string, fail bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.opening[acct]; !ok {
		return fmt.Errorf("未知账户 %s", acct)
	}
	for _, e := range l.journal {
		if e.Ref == ref && e.Kind == "refund" {
			// 幂等重试：流水已在，只补账面；故障则账面继续缺着。
			if l.balance[acct] < l.opening[acct] {
				if fail {
					return fmt.Errorf("退款补账失败 ref=%s（流水已写，账面仍缺 %d）", ref, amt)
				}
				l.balance[acct] += amt
			}
			return nil
		}
	}
	l.journal = append(l.journal, Entry{Account: acct, Ref: ref, Kind: "refund", Amount: amt})
	if fail {
		return fmt.Errorf("退款入账失败 ref=%s（流水已写，账面未动）", ref)
	}
	l.balance[acct] += amt
	return nil
}

// Reconcile 用流水推算应有余额并与实际账面核对。
// diff = 实际账面 - 流水推算值；diff != 0 即账面与流水对不上。
func (l *Ledger) Reconcile(acct string) (actual, expected, diff, journalEntries int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sum := 0
	for _, e := range l.journal {
		if e.Account == acct {
			sum += e.Amount
			journalEntries++
		}
	}
	expected = l.opening[acct] + sum
	actual = l.balance[acct]
	return actual, expected, actual - expected, journalEntries
}

// JournalLen 返回流水总笔数。
func (l *Ledger) JournalLen() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.journal)
}
