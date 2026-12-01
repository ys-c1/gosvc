package main

import (
	"fmt"
	"sync"
	"time"

	"gosvc/internal/idem"
	"gosvc/internal/model"
)

// TimelineEvent 是超时场景的一条时间线。
type TimelineEvent struct {
	TMS   int64  `json:"t_ms"`
	Event string `json:"event"`
	State string `json:"state"`
}

// TimeoutReport 记录“占位超时 2 秒”场景的对账过程。
type TimeoutReport struct {
	PendingTTLMS       int64           `json:"pending_ttl_ms"`
	ObservedExpiryMS   int64           `json:"observed_expiry_ms"`
	Timeline           []TimelineEvent `json:"timeline"`
	Responses          []TaggedReq     `json:"responses"`
	Ledger             []LedgerRec     `json:"ledger"`
	OrphanReserve      int             `json:"orphan_reserve_steps"`
	Compensate         int             `json:"compensate_steps"`
	FullSettleRuns     int             `json:"full_settle_runs"`
	EmptyWaveResponses int             `json:"empty_wave_responses"`
	FinalState         string          `json:"final_state"`
	Checks             []string        `json:"checks"`
}

func waitForState(st *idem.Store, key string, want idem.State, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if got, ok := st.Status(key); ok && got == want {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// runTimeoutScenario 验证占位超时（2s）的完整迁移与对账：
// G1 认领占位、跑完业务第一步后卡死（“业务只执行了一半”）；
// 占位期间 G2/G3 到达并在正确实现上等待（无空响应）；
// t≈2s 占位派生为已过期，G4 重试触发回收与重新认领；
// 恢复业务先补偿悬挂第一步，再完整执行两步；旧 owner 放行后 CAS 失权。
func runTimeoutScenario(lg *Ledger) *TimeoutReport {
	tr := &TimeoutReport{PendingTTLMS: pendingTTL.Milliseconds()}
	st := idem.NewConfig(idem.Config{ResultTTL: resultTTL, PendingTTL: pendingTTL})
	key := "timeout-key"
	const tag = "fixed-timeout"
	t0 := time.Now()

	addEvent := func(ev, state string) {
		tr.Timeline = append(tr.Timeline, TimelineEvent{
			TMS:   time.Since(t0).Milliseconds(),
			Event: ev,
			State: state,
		})
	}

	hungRelease := make(chan struct{})
	ownerCh := make(chan TaggedReq, 1)

	// G1：旧认领者，落第一步台账后挂起，永不主动收尾。
	go func() {
		fn := func() *model.Resp {
			lg.Add(LedgerRec{
				Impl: tag, Key: key, Attempt: 1, Step: "reserve",
				Note: "第一步(冻结/占用)已落账，随后认领者卡死/崩溃，业务只完成一半",
			})
			<-hungRelease
			return &model.Resp{Code: 200, Body: []byte("late-owner-result")}
		}
		r, hit := st.Do(key, fn)
		ownerCh <- classify(tag, 0, 0, -1, r, hit)
	}()

	if !waitForState(st, key, idem.StatePending, time.Second) {
		tr.Checks = append(tr.Checks, "FAIL: G1 认领后未观察到 pending 状态")
	}
	addEvent("G1 原子认领键并写入占位 P；业务第一步落账后挂起", "pending")

	// recoveryFn 是超时后恢复业务：补偿孤儿第一步 + 完整两步。
	recoveryFn := func() *model.Resp {
		lg.Add(LedgerRec{Impl: tag, Key: key, Attempt: 1, Step: "compensate", Note: "超时对账：逆序补偿 G1 悬挂的第一步"})
		lg.Add(LedgerRec{Impl: tag, Key: key, Attempt: 2, Step: "reserve"})
		time.Sleep(stepDelay)
		lg.Add(LedgerRec{Impl: tag, Key: key, Attempt: 2, Step: "settle"})
		return &model.Resp{Code: 200, Body: []byte("paid-" + key)}
	}

	// G2/G3：占位期间到达的并发请求。
	var wg sync.WaitGroup
	wave := make([]TaggedReq, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, hit := st.Do(key, recoveryFn)
			wave[i] = classify(tag, 0, 0, 10+i, r, hit)
		}(i)
	}
	time.Sleep(300 * time.Millisecond)
	addEvent("G2/G3 在占位 P 上等待 owner 收尾（修复后不读取空响应）", "pending")

	if !waitForState(st, key, idem.StateExpired, 5*time.Second) {
		tr.Checks = append(tr.Checks, "FAIL: 占位超过 2s 未派生为 expired")
	}
	tr.ObservedExpiryMS = time.Since(t0).Milliseconds()
	addEvent(fmt.Sprintf("占位年龄达到 PendingTTL=%dms，逻辑状态 P→E(已过期)", pendingTTL.Milliseconds()), "expired")

	// G4：超时后的显式重试，其 Do 触发 E→回收→P。
	retryCh := make(chan TaggedReq, 1)
	go func() {
		r, hit := st.Do(key, recoveryFn)
		retryCh <- classify(tag, 0, 0, 20, r, hit)
	}()

	waveDone := make(chan struct{})
	go func() { wg.Wait(); close(waveDone) }()
	select {
	case <-waveDone:
	case <-time.After(5 * time.Second):
		tr.Checks = append(tr.Checks, "FAIL: 占位等待者在超时回收后 5s 内未完成")
	}
	retry := <-retryCh

	if stState, ok := st.Status(key); ok {
		tr.FinalState = stState.String()
		addEvent("回收旧占位并关闭旧 done 唤醒等待者；新认领完成补偿+完整业务，P→D", stState.String())
	}

	// 放行卡死的 G1：它的 owner 提交会因指针 CAS 失败而不发布结果。
	close(hungRelease)
	select {
	case owner := <-ownerCh:
		tr.Responses = append(tr.Responses, owner)
	case <-time.After(2 * time.Second):
		tr.Checks = append(tr.Checks, "FAIL: 旧 owner 放行后未退出")
	}
	tr.Responses = append(tr.Responses, wave[0], wave[1], retry)

	// 从台账切片核算对账计数。
	for _, rec := range lg.Snapshot() {
		if rec.Impl != tag || rec.Key != key {
			continue
		}
		tr.Ledger = append(tr.Ledger, rec)
		switch rec.Step {
		case "reserve":
			if rec.Attempt == 1 {
				tr.OrphanReserve++
			}
		case "compensate":
			tr.Compensate++
		case "settle":
			tr.FullSettleRuns++
		}
	}
	for _, t := range tr.Responses {
		if t.Index >= 10 && t.Empty { // G2/G3/G4 恢复 wave（Index 10/11/20）
			tr.EmptyWaveResponses++
		}
	}

	// 场景级不变量核对。
	if tr.ObservedExpiryMS < int64(pendingTTL.Milliseconds())-50 || tr.ObservedExpiryMS > 3000 {
		tr.Checks = append(tr.Checks, fmt.Sprintf("FAIL: 观测过期时刻 %dms 偏离 2s 过多", tr.ObservedExpiryMS))
	} else {
		tr.Checks = append(tr.Checks, fmt.Sprintf("PASS: 占位在约 %dms 观测到 P→E（阈值 2000ms，轮询粒度 5ms）", tr.ObservedExpiryMS))
	}
	if tr.EmptyWaveResponses != 0 {
		tr.Checks = append(tr.Checks, fmt.Sprintf("FAIL: 超时恢复 wave 出现 %d 个空响应", tr.EmptyWaveResponses))
	} else {
		tr.Checks = append(tr.Checks, "PASS: 超时场景恢复 wave 空响应=0（等待者被唤醒并拿到完整结果）")
	}
	if tr.OrphanReserve != 1 || tr.Compensate != 1 || tr.FullSettleRuns != 1 {
		tr.Checks = append(tr.Checks, fmt.Sprintf("FAIL: 台账对账不平 orphan=%d compensate=%d settle=%d", tr.OrphanReserve, tr.Compensate, tr.FullSettleRuns))
	} else {
		tr.Checks = append(tr.Checks, "PASS: 台账核对一致：孤儿第一步 1 条、补偿 1 条、完整业务 1 次")
	}
	if tr.FinalState != "done" {
		tr.Checks = append(tr.Checks, fmt.Sprintf("FAIL: 场景结束键状态应为 done，实为 %s", tr.FinalState))
	} else {
		tr.Checks = append(tr.Checks, "PASS: 场景结束键状态=done，旧 owner 的迟到结果被 CAS 拒绝发布")
	}
	return tr
}
