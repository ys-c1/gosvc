package connlab

import (
	"fmt"
	"sort"
	"strings"
)

// BizState 是实验用的最小业务状态：本地 DB 表 + 远程副作用资源。
// 它让"原子性缺口"可被机器判定，而不是停留在口头论证。
type BizState struct {
	// Orders 是本地数据库已提交的订单（orderID -> true）。
	Orders map[string]bool
	// Coupons 是远程优惠券状态（couponID -> locked/released）。
	Coupons map[string]string
	// Charges 是远程支付扣款状态（payID -> charged/refunded）。
	Charges map[string]string
	// Log 是按发生顺序记录的副作用日志（含补偿）。
	Log []string
}

// NewBizState 建空状态。
func NewBizState() *BizState {
	return &BizState{
		Orders:  map[string]bool{},
		Coupons: map[string]string{},
		Charges: map[string]string{},
	}
}

func (s *BizState) logf(format string, args ...any) {
	s.Log = append(s.Log, fmt.Sprintf(format, args...))
}

// SnapshotOrders 复制本地订单表，用于模拟 DB 事务回滚。
func (s *BizState) SnapshotOrders() map[string]bool {
	m := make(map[string]bool, len(s.Orders))
	for k, v := range s.Orders {
		m[k] = v
	}
	return m
}

// RestoreOrders 用快照回滚本地 DB。
func (s *BizState) RestoreOrders(snap map[string]bool) {
	s.Orders = make(map[string]bool, len(snap))
	for k, v := range snap {
		s.Orders[k] = v
	}
}

// Consistent 判定业务终态是否满足"订单成立则远程占用成立；
// 订单不成立则远程副作用必须已补偿"的业务不变式。
func (s *BizState) Consistent() bool {
	for cid, st := range s.Coupons {
		if st == "locked" && !s.Orders["order-"+cid] {
			return false // 远程已锁券，本地订单却不存在 -> 孤儿副作用
		}
	}
	for pid, st := range s.Charges {
		if st == "charged" && !s.Orders["order-"+pid] {
			return false // 远程已扣款，本地订单却不存在 -> 资损缺口
		}
	}
	return true
}

// Gap 用一句话描述不一致缺口；一致时返回空串。
func (s *BizState) Gap() string {
	var gaps []string
	for _, cid := range sortedKeys(s.Coupons) {
		if s.Coupons[cid] == "locked" && !s.Orders["order-"+cid] {
			gaps = append(gaps, fmt.Sprintf("优惠券 %s 远程已锁定，但本地订单 order-%s 已回滚", cid, cid))
		}
	}
	for _, pid := range sortedKeys(s.Charges) {
		if s.Charges[pid] == "charged" && !s.Orders["order-"+pid] {
			gaps = append(gaps, fmt.Sprintf("支付 %s 远程已扣款，但本地订单 order-%s 已回滚", pid, pid))
		}
	}
	return strings.Join(gaps, "；")
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// AtomicityResult 是一个原子性实验场景的结果。
type AtomicityResult struct {
	Scenario    string   `json:"scenario"`
	Title       string   `json:"title"`
	MovedOut    bool     `json:"moved_out"`   // 远程调用是否在 DB 事务/连接之外执行
	FailureInj  string   `json:"failure_inj"` // 注入的故障
	DBRollback  bool     `json:"db_rollback"` // 本地 DB 是否回滚
	Compensated bool     `json:"compensated"` // 远程副作用是否被补偿
	Consistent  bool     `json:"consistent"`  // 终态是否满足业务不变式
	Gap         string   `json:"gap,omitempty"`
	Log         []string `json:"log"`
}

// ScenarioInTxRollback 场景 A：远程调用在事务内（连接持有期间）执行，
// 随后本地步骤失败，DB 事务回滚。
//
// 关键事实：DB 回滚只能撤销本地表，管不到已经发出的 HTTP 远程调用。
// 若远程步注册了 Undo（与 internal/tx 的 Step.Undo 同一机制），
// 执行逆序补偿；本场景演示"无补偿"时缺口同样存在——
// 这说明把远程放进 DB 事务并不会获得跨系统原子性，只会白占连接。
func ScenarioInTxRollback() *AtomicityResult {
	s := NewBizState()
	r := &AtomicityResult{
		Scenario: "in_tx_rollback", Title: "远程在事务内、本地失败、无远程补偿",
	}
	snap := s.SnapshotOrders() // BEGIN
	s.logf("BEGIN 本地事务, 借出连接")
	s.Coupons["C1"] = "locked"
	s.logf("远程 coupon.lock(C1) -> locked (事务内, 连接仍持有, 耗时 200ms)")
	s.Orders["order-C1"] = true
	s.logf("本地 orders.insert order-C1 -> ok")
	// 注入：下一步（幂等标记/提交）失败。
	s.logf("注入故障: 提交阶段死锁, COMMIT 失败")
	s.RestoreOrders(snap)
	r.DBRollback = true
	s.logf("ROLLBACK 本地订单表 -> 恢复快照; 连接归还")
	r.Consistent = s.Consistent()
	r.Gap = s.Gap()
	r.Log = s.Log
	return r
}

// ScenarioOutOfTxGap 场景 B：把远程调用移出事务（先调远程，再开短事务），
// 本地事务提交失败，且没有挂补偿。这正是题目要求证明的
// "移出事务能释放连接，但会失去原子性"——存在一个可达交错使业务
// 操作不再 all-or-nothing。
func ScenarioOutOfTxGap() *AtomicityResult {
	s := NewBizState()
	r := &AtomicityResult{
		Scenario: "out_of_tx_no_compensation", Title: "远程移出事务、本地提交失败、无补偿",
		MovedOut: true, FailureInj: "本地事务 COMMIT 失败",
	}
	s.Coupons["C1"] = "locked"
	s.logf("事务外远程 coupon.lock(C1) -> locked (此时不持有 DB 连接)")
	snap := s.SnapshotOrders() // 之后才 BEGIN 短事务
	s.logf("BEGIN 短事务, 借出连接 (仅本地写)")
	s.Orders["order-C1"] = true
	s.logf("本地 orders.insert order-C1 -> ok")
	s.logf("注入故障: COMMIT 失败 (连接持有时长只剩本地 12ms)")
	s.RestoreOrders(snap)
	r.DBRollback = true
	s.logf("ROLLBACK 本地订单; 连接归还 -> 远程锁券仍是 locked, 无人补偿")
	r.Consistent = s.Consistent()
	r.Gap = s.Gap()
	r.Log = s.Log
	return r
}

// ScenarioOutOfTxSaga 场景 C：同样移出 + 故障，但编排器按逆序执行
// 已成功远程步的补偿（coupon.release），终态重新一致。
// 这就是 M 集合要求 Compensable 的原因：外移必须带得回退路径。
func ScenarioOutOfTxSaga() *AtomicityResult {
	s := NewBizState()
	r := &AtomicityResult{
		Scenario: "out_of_tx_with_saga", Title: "远程移出事务、失败后逆序补偿 (saga)",
		MovedOut: true, FailureInj: "本地事务 COMMIT 失败", Compensated: true,
	}
	s.Coupons["C1"] = "locked"
	s.logf("事务外远程 coupon.lock(C1) -> locked (补偿已注册: coupon.release)")
	snap := s.SnapshotOrders()
	s.logf("BEGIN 短事务, 借出连接")
	s.Orders["order-C1"] = true
	s.logf("本地 orders.insert order-C1 -> ok")
	s.logf("注入故障: COMMIT 失败")
	s.RestoreOrders(snap)
	r.DBRollback = true
	s.logf("ROLLBACK 本地订单")
	// saga 逆序补偿：只有一个远程步，执行其 Undo。
	s.Coupons["C1"] = "released"
	s.logf("SAGA 补偿 coupon.release(C1) -> released (逆序 Undo)")
	s.logf("连接早已归还; 终态业务不变式成立")
	r.Consistent = s.Consistent()
	r.Gap = s.Gap()
	r.Log = s.Log
	return r
}

// AllAtomicityScenarios 跑全部三个场景。
func AllAtomicityScenarios() []*AtomicityResult {
	return []*AtomicityResult{
		ScenarioInTxRollback(),
		ScenarioOutOfTxGap(),
		ScenarioOutOfTxSaga(),
	}
}
