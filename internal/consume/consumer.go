// Package consume 实现消息消费的位点提交时机状态机，用来核验
// “先提交位点再处理（T0）”与“先处理后提交（T3）”两种顺序在失败/重启下的
// 丢失与重复语义。实验室（artifacts/offset_lab/verify_offset.py）的大规模
// 四组对账与本包的单元级不变量一一对应。
//
// 处理阶段被拆成三个顺序步骤（与 internal/tx.Unit 的顺序执行 + 逆序补偿同构）：
//
//	S1 validate     校验解析，无业务效果
//	S2 appendBill   追加 append-only 账单流水（业务效果在边界 B2 持久化）
//	S3 finalize     收尾步骤；测试可注入失败
//
// 三个步骤形成四个边界 B0..B3，提交时机集合 CommitTimingSet 恰为这四个边界，
// 基数等于 PhaseBoundaries 的长度。
package consume

import (
	"errors"
	"fmt"
	"time"

	"gosvc/internal/idem"
	"gosvc/internal/model"
	"gosvc/internal/tx"
)

// TimingID 是提交时机标识。
type TimingID string

const (
	// T0 在 B0（处理开始前）提交位点 —— 事故构型：先提交再处理。
	T0 TimingID = "T0"
	// T1 在 B1（校验后、落账前）提交。
	T1 TimingID = "T1"
	// T2 在 B2（账单落账后、收尾步前）提交 —— 条件可接受。
	T2 TimingID = "T2"
	// T3 在 B3（整个处理阶段成功后）提交 —— 严格不丢契约下的推荐时机。
	T3 TimingID = "T3"
)

// Boundary 是处理阶段边界标识。
type Boundary string

const (
	B0 Boundary = "beta0_before_process"
	B1 Boundary = "beta1_after_validate"
	B2 Boundary = "beta2_after_bill"
	B3 Boundary = "beta3_phase_done"
)

// PhaseBoundaries 是处理阶段的全部边界（3 步 -> 4 边界）。
var PhaseBoundaries = []Boundary{B0, B1, B2, B3}

// Timing 描述一个候选提交时机及其在“不丢处理”契约下的裁决。
type Timing struct {
	ID         TimingID
	Index      int // 对应边界序号 0..3
	Boundary   Boundary
	Phase      string // 提交相对于处理阶段的位置
	StrictSafe bool   // 是否严格满足不丢契约
	Verdict    string // UNSAFE_LOSS | CONDITIONAL | SAFE_NO_LOSS
	Rule       string // 裁决理由
}

// CommitTimingSet 是可接受（消费者可在其上提交位点）的时机集合：
// 与处理阶段边界一一对应，len(CommitTimingSet) == len(PhaseBoundaries)。
var CommitTimingSet = []Timing{
	{ID: T0, Index: 0, Boundary: B0, Phase: "commit_before_process",
		StrictSafe: false, Verdict: "UNSAFE_LOSS",
		Rule: "提交早于任何处理；提交即兑现投递义务，其后失败/崩溃不会重投，必然丢处理"},
	{ID: T1, Index: 1, Boundary: B1, Phase: "after_validate",
		StrictSafe: false, Verdict: "UNSAFE_LOSS",
		Rule: "校验后、业务效果持久化前提交；此后失败同样使消息永久完成"},
	{ID: T2, Index: 2, Boundary: B2, Phase: "after_bill_effect",
		StrictSafe: false, Verdict: "CONDITIONAL",
		Rule: "账单效果已持久；仅当剩余收尾步幂等可重放或与账单同事务时才可接受"},
	{ID: T3, Index: 3, Boundary: B3, Phase: "after_phase_success",
		StrictSafe: true, Verdict: "SAFE_NO_LOSS",
		Rule: "全部成功后才提交；失败时位点不前进，重投保证不丢，代价是重复消费、业务须幂等"},
}

// ErrInjectedFailure 是测试注入的步骤失败。
var ErrInjectedFailure = errors.New("injected step failure")

// BillRow 是账单台账中的一行（append-only）。
type BillRow struct {
	Run     string
	Key     string // 业务键（账单号）；同一 Key 的多行即“两条一样的记录”
	BillID  string
	Amount  int
	Attempt int
}

// BillLedger 是内存版 append-only 账单台账。
type BillLedger struct {
	Rows []BillRow
}

// Append 追加一条账单。
func (l *BillLedger) Append(run, key string, amount, attempt int) BillRow {
	row := BillRow{Run: run, Key: key, BillID: fmt.Sprintf("%s-%s-a%d", run, key, attempt),
		Amount: amount, Attempt: attempt}
	l.Rows = append(l.Rows, row)
	return row
}

// DuplicateRows 按业务键统计超出首行的重复条数：Σ_k (count(k)-1)。
func (l *BillLedger) DuplicateRows() int {
	cnt := map[string]int{}
	for _, r := range l.Rows {
		cnt[r.Key]++
	}
	dup := 0
	for _, c := range cnt {
		if c > 1 {
			dup += c - 1
		}
	}
	return dup
}

// OffsetBook 是持久化位点账本（模拟 broker/消费进度）。
type OffsetBook struct {
	committed map[string]Boundary // 消息业务键 -> 已持久提交的边界
}

// NewOffsetBook 建位点账本。
func NewOffsetBook() *OffsetBook { return &OffsetBook{committed: map[string]Boundary{}} }

// Commit 持久化某消息在指定边界的位点提交。
func (o *OffsetBook) Commit(key string, b Boundary) { o.committed[key] = b }

// CommittedBoundary 返回消息已提交的边界；未提交返回空串。
func (o *OffsetBook) CommittedBoundary(key string) (Boundary, bool) {
	b, ok := o.committed[key]
	return b, ok
}

// RedeliverAfterRestart 模拟消费者/进程重启后流是否会重投该消息：
// 位点未在故障前持久提交 => 重投；已提交 => 不重投（处理丢失）。
func (o *OffsetBook) RedeliverAfterRestart(key string) bool {
	_, ok := o.committed[key]
	return !ok
}

// AttemptRecord 是一次投递尝试的逐条日志。
type AttemptRecord struct {
	Key             string
	Attempt         int
	Timing          TimingID
	CommitBoundary  Boundary // 本次尝试是否发生位点提交（空=未提交）
	FailedStep      string
	RollbackID      string
	BillIDs         []string
	IdemHit         bool
	Outcome         string // ok | failed
	RedeliverReason string
	OffsetState     string
}

// MessageResult 是一条消息跑完消费循环后的对账结果。
type MessageResult struct {
	Key        string
	Attempts   int
	Rollbacks  int
	BillRows   int
	Duplicates int
	IdemHits   int
	Lost       bool // 先提交且失败、又无重试层时，处理永久丢失
	FinalBound Boundary
	AttemptLog []AttemptRecord
}

// Config 控制一条消息的消费构型。
type Config struct {
	RunID  string
	Timing TimingID
	// Idempotent 为 true 时 S2 经 idem.Store 去重（镜像业务侧幂等表）。
	Idempotent bool
	// RetryAfterRollback 仅对 T0 有意义：T0 位点已提前提交，但若消费者自带
	// 进程内回滚-重驱循环（题面事故完整构型），仍继续重试。
	RetryAfterRollback bool
	// FailAt 给定第 attempt 次尝试（1 基）的 S3 是否失败。
	FailAt func(attempt int) bool
	// MaxAttempts 安全阀，默认 64。
	MaxAttempts int
}

// Consumer 是带日志、台账、位点、幂等表的消费者。
type Consumer struct {
	Ledger  *BillLedger
	Offsets *OffsetBook
	Idem    *idem.Store
	Logs    []AttemptRecord
}

// NewConsumer 建消费者（幂等表 TTL 由调用方给定）。
func NewConsumer(idemTTL time.Duration) *Consumer {
	return &Consumer{Ledger: &BillLedger{}, Offsets: NewOffsetBook(), Idem: idem.New(idemTTL)}
}

// RunMessage 按构型消费一条消息，返回逐条对账结果并把尝试日志挂到 Consumer.Logs。
func (c *Consumer) RunMessage(key string, amount int, cfg Config) *MessageResult {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 64
	}
	if cfg.FailAt == nil {
		cfg.FailAt = func(int) bool { return false }
	}
	res := &MessageResult{Key: key}

	// T0：处理开始前在 B0 持久提交位点（每消息一次）。
	if cfg.Timing == T0 {
		c.Offsets.Commit(key, B0)
	}

	for attempt := 1; attempt <= cfg.MaxAttempts; attempt++ {
		rec := AttemptRecord{Key: key, Attempt: attempt, Timing: cfg.Timing}
		var billIDs []string
		idemHit := false

		unit := tx.New()
		// S1 validate
		unit.Do(func() error { return nil }, nil)
		// S2 append_bill
		unit.Do(func() error {
			if cfg.Idempotent {
				_, hit := c.Idem.Do("bill:"+key, func() *model.Resp {
					row := c.Ledger.Append(cfg.RunID, key, amount, attempt)
					billIDs = append(billIDs, row.BillID)
					return &model.Resp{Code: 200, Body: []byte("bill appended")}
				})
				idemHit = hit
				if hit {
					res.IdemHits++
				}
				return nil
			}
			row := c.Ledger.Append(cfg.RunID, key, amount, attempt)
			billIDs = append(billIDs, row.BillID)
			return nil
		}, nil) // 事故口径：账单为 append-only，未注册补偿 undo
		// S3 finalize：注入失败
		unit.Do(func() error {
			if cfg.FailAt(attempt) {
				return fmt.Errorf("%w: finalize attempt=%d", ErrInjectedFailure, attempt)
			}
			return nil
		}, nil)

		err := unit.Commit()
		rec.BillIDs = append([]string(nil), billIDs...)
		rec.IdemHit = idemHit

		if err != nil {
			res.Rollbacks++
			rec.FailedStep = "finalize"
			rec.RollbackID = fmt.Sprintf("RB-%s-%s-a%d", cfg.RunID, key, attempt)
			rec.Outcome = "failed"
			if cfg.Timing == T0 && !cfg.RetryAfterRollback {
				// G1/G2 canonical：位点已提交、无重试层 -> 消息永久完成，处理丢失。
				rec.CommitBoundary = B0
				rec.OffsetState = "committed_before_process"
				c.Logs = append(c.Logs, rec)
				res.AttemptLog = append(res.AttemptLog, rec)
				res.Attempts = attempt
				res.Lost = true
				res.FinalBound = B0
				res.BillRows = countKeyRunRows(c.Ledger.Rows, key, cfg.RunID)
				res.Duplicates = c.Ledger.DuplicateRows()
				return res
			}
			// 可重投构型
			if cfg.Timing == T3 {
				rec.RedeliverReason = "offset_uncommitted"
				rec.OffsetState = "uncommitted"
			} else {
				rec.RedeliverReason = "inproc_rollback_redrive"
				rec.OffsetState = "committed_before_process_once"
			}
			c.Logs = append(c.Logs, rec)
			res.AttemptLog = append(res.AttemptLog, rec)
			continue
		}

		// 本次尝试成功
		rec.Outcome = "ok"
		if cfg.Timing == T3 {
			// T3：整个阶段成功后才在 B3 提交
			c.Offsets.Commit(key, B3)
			rec.CommitBoundary = B3
			rec.OffsetState = "committed_after_success"
			res.FinalBound = B3
		} else {
			rec.CommitBoundary = B0
			rec.OffsetState = "committed_before_process"
			res.FinalBound = B0
		}
		c.Logs = append(c.Logs, rec)
		res.AttemptLog = append(res.AttemptLog, rec)
		res.Attempts = attempt
		res.BillRows = countKeyRunRows(c.Ledger.Rows, key, cfg.RunID)
		res.Duplicates = c.Ledger.DuplicateRows()
		return res
	}

	res.Lost = true
	return res
}

// CommittedBeforeFault 是证明一的纯函数判定：时机 T_j 的提交边界 B_j 先于
// 故障步 S_k（k=1..3）到达，当且仅当 j < k（T0 的 j=0 对任何步都成立）。
// 返回 true 表示故障前位点已持久提交 -> 重启不重投 -> 丢处理。
func CommittedBeforeFault(t TimingID, faultStepNo int) bool {
	j := -1
	for _, tm := range CommitTimingSet {
		if tm.ID == t {
			j = tm.Index
		}
	}
	if j < 0 || faultStepNo < 1 || faultStepNo > 3 {
		return false
	}
	return j < faultStepNo
}

func countKeyRunRows(rows []BillRow, key, run string) int {
	n := 0
	for _, r := range rows {
		if r.Key == key && r.Run == run {
			n++
		}
	}
	return n
}
