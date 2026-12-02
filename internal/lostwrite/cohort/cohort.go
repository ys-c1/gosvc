// Package cohort 跑一轮“同一行、N 个并发事务”的更新实验。
//
// 双栅栏语义（start/readDone/writeGate）只作用于首轮尝试，保证：
//  1. N 个事务同时开始；
//  2. 所有事务都完成 SELECT 之后才放行 UPDATE；
//  3. 因而首轮每个事务读到的都是同一旧版本，N 次更新彼此构成并发重合，
//     “重合次数”确定为 N-1，可与日志重算结果逐条核对。
//
// 带版本协议冲突后的重试不再进全局栅栏（参与方数量逐轮变化），
// 按退避重新读-改-写，与真实乐观锁重试行为一致。
package cohort

import (
	"fmt"
	"sync"
	"time"

	"gosvc/internal/lostwrite/table"
)

const (
	// ModeNoVersion 对应 UPDATE ... WHERE id=?，不带版本号。
	ModeNoVersion = "no_version"
	// ModeVersioned 对应 UPDATE ... WHERE id=? AND version=?，冲突重试。
	ModeVersioned = "versioned"

	rowID = "r1"

	// MaxAttempts 是带版本协议单事务最大尝试次数（含首次）。
	MaxAttempts = 32
	// BaseBackoff 是冲突退避基数，第 attempt 次冲突后 sleep BaseBackoff*attempt（含抖动）。
	BaseBackoff = 300 * time.Microsecond
)

// TxnStat 是单个事务的结局统计。
type TxnStat struct {
	TxnID       int
	Committed   bool
	Attempts    int
	Conflicts   int
	Lost        bool // 仅 no_version 协议可能为 true
	LatencyUS   int64
	BaseVersion int64
}

// Result 是一轮并发实验的汇总。
type Result struct {
	Table       string
	Protocol    string
	Concurrency int
	Round       int
	Txns        []TxnStat
	// 聚合量
	Committed int
	Lost      int
	Conflicts int // 冲突尝试总次数（= 重试总次数）
	Retries   int
	Aborted   int // 达到 MaxAttempts 仍未提交的事务数
}

// Latencies 返回每事务端到端延迟（微秒），用于尾延迟统计。
func (r Result) Latencies() []int64 {
	out := make([]int64, len(r.Txns))
	for i, t := range r.Txns {
		out[i] = t.LatencyUS
	}
	return out
}

// Run 在 tb 的同一行上跑 N 个并发更新事务。
//
// mode 为 ModeNoVersion 时全部盲写；为 ModeVersioned 时带版本谓词，
// 冲突后按线性退避重新读-改-写，直到提交或达到 MaxAttempts。
func Run(tb *table.Table, mode string, n, round int, rngSeed int64) Result {
	res := Result{Table: tb.Name, Protocol: mode, Concurrency: n, Round: round}

	var start, readDone, writeGate sync.WaitGroup
	start.Add(1)
	readDone.Add(n)
	writeGate.Add(1)

	var mu sync.Mutex
	stats := make([]TxnStat, n)

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(txnID int) {
			defer wg.Done()
			operator := fmt.Sprintf("op-%02d", txnID)

			start.Wait() // 栅栏 1：同时起跑
			txnStart := time.Now()

			st := TxnStat{TxnID: txnID}
			attempt := 0
			for {
				attempt++
				row, _ := tb.Read(rowID, n, round, txnID, attempt, mode)
				if attempt == 1 {
					st.BaseVersion = row.Version
					readDone.Done()  // 报告首轮读完成
					writeGate.Wait() // 栅栏 2：等所有人首轮读完再写
				}

				var op table.Op
				var err error
				if mode == ModeVersioned {
					op, err = tb.Update(rowID, row.Version, true,
						fmt.Sprintf("v-by-%s-a%d", operator, attempt), operator,
						n, round, txnID, attempt, mode)
				} else {
					op, err = tb.Update(rowID, row.Version, false,
						fmt.Sprintf("v-by-%s", operator), operator,
						n, round, txnID, attempt, mode)
				}

				if mode == ModeVersioned && err == table.ErrConflict {
					st.Conflicts++
					if attempt >= MaxAttempts {
						break
					}
					backoff(txnID, attempt, rngSeed) // 退避后重读，不再进首轮栅栏
					continue
				}
				if err == nil {
					st.Committed = true
					st.Attempts = attempt
					st.Lost = op.Lost
				}
				break
			}
			st.LatencyUS = time.Since(txnStart).Microseconds()

			mu.Lock()
			stats[txnID] = st
			mu.Unlock()
		}(i)
	}

	// 开跑；所有事务完成首轮读之后打开写栅栏。
	start.Done()
	readDone.Wait()
	writeGate.Done()
	wg.Wait()

	res.Txns = stats
	for _, st := range stats {
		if st.Committed {
			res.Committed++
		} else {
			res.Aborted++
		}
		if st.Lost {
			res.Lost++
		}
		res.Conflicts += st.Conflicts
	}
	res.Retries = res.Conflicts
	return res
}

// RunInsert 在只追加表上跑 N 个并发 INSERT，作为“无覆盖”对照。
func RunInsert(tb *table.Table, n, round int) Result {
	res := Result{Table: tb.Name, Protocol: "insert", Concurrency: n, Round: round}
	var start sync.WaitGroup
	start.Add(1)
	var wg sync.WaitGroup
	stats := make([]TxnStat, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(txnID int) {
			defer wg.Done()
			start.Wait()
			t0 := time.Now()
			tb.Insert(fmt.Sprintf("op-%02d", txnID), fmt.Sprintf("log-%d", txnID), n, round, txnID)
			stats[txnID] = TxnStat{TxnID: txnID, Committed: true, Attempts: 1, LatencyUS: time.Since(t0).Microseconds()}
		}(i)
	}
	start.Done()
	wg.Wait()
	res.Txns = stats
	res.Committed = n
	return res
}

// backoff 是冲突退避：BaseBackoff*attempt + 同量级抖动。
// 用轻量 xorshift 产生每事务独立的抖动，避免争抢全局随机源；种子可复现。
func backoff(txnID, attempt int, seed int64) {
	x := uint64(seed) ^ uint64(txnID)*1000003 ^ uint64(attempt)*97
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	jitter := time.Duration(x % uint64(BaseBackoff))
	time.Sleep(BaseBackoff*time.Duration(attempt) + jitter)
}
