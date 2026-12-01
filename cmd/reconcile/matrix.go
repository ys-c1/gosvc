package main

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"gosvc/internal/idem"
	"gosvc/internal/model"
)

// 实验参数（题目约定：四组并发度含 2 与 16；占位超时 2 秒）。
const (
	roundsDefault = 32
	stepDelay     = 8 * time.Millisecond // 业务每一步的模拟耗时，两步构成占位窗口
	pendingTTL    = 2 * time.Second      // 占位超时（题目指定）
	resultTTL     = 60 * time.Second     // 有结果 TTL
)

// 三种实现的标识。
const (
	implLegacy   = "legacy-2state-misread"
	implSkeleton = "skeleton-v4f9c980"
	implFixed    = "fixed-3state"
)

// levels 是题目要求核对的四组并发度，端点即题目点名的 2 与 16。
var levels = []int{2, 4, 8, 16}

// ConfigSnapshot 记录实验参数，写入对账记录以便复现。
type ConfigSnapshot struct {
	Levels             []int   `json:"concurrency_levels"`
	Rounds             int     `json:"rounds_per_level"`
	RequestsPerCell    int     `json:"requests_per_cell,omitempty"`
	StepDelayMS        int64   `json:"biz_step_delay_ms"`
	PendingTTLSeconds  float64 `json:"pending_ttl_seconds"`
	ResultTTLSeconds   float64 `json:"result_ttl_seconds"`
	BaselineTTLSeconds float64 `json:"baseline_ttl_seconds"`
	Barrier            string  `json:"start_barrier"`
}

// RoundStat 是单轮（同一个键、C 个并发请求）的对账小计。
type RoundStat struct {
	Round          int   `json:"round"`
	Requests       int   `json:"requests"`
	Empty          int   `json:"empty_responses"`
	Ok             int   `json:"ok_responses"`
	Other          int   `json:"other_responses"`
	BusinessSettle int   `json:"business_settle_runs"`
	EmptyCodes     []int `json:"empty_codes,omitempty"`
}

// Cell 是一个 (实现, 并发度) 组合的汇总与偏差核对。
type Cell struct {
	Impl     string `json:"impl"`
	ImplDesc string `json:"impl_desc"`
	Level    int    `json:"concurrency"`
	Rounds   int    `json:"rounds"`
	Requests int    `json:"requests"`

	EmptyResponses  int `json:"empty_responses"`
	OkResponses     int `json:"ok_responses"`
	OtherResponses  int `json:"other_responses"`
	CacheHits       int `json:"cache_hits"`
	BusinessRuns    int `json:"business_runs_settle"`
	ReserveSteps    int `json:"reserve_steps"`
	CompensateSteps int `json:"compensate_steps"`

	// 与对账记录核对的期望与偏差。
	ExpectedEmpty        int `json:"expected_empty"`         // 幂等成立时空响应应为 0
	EmptyDeviation       int `json:"empty_deviation"`        // 实测空响应 - 期望
	PredictedDefectEmpty int `json:"predicted_defect_empty"` // 缺陷基线按 R*(C-1) 的预测
	EmptyVsPrediction    int `json:"empty_vs_prediction"`    // 实测 - 缺陷预测（应为 0，说明复现稳定）
	ExpectedBusinessRuns int `json:"expected_business_runs"` // 每个键恰好一次完整业务 = 轮数
	BusinessDeviation    int `json:"business_deviation"`     // 实测业务执行 - 期望

	PerRound []RoundStat `json:"per_round"`
}

func implDesc(impl string) string {
	switch impl {
	case implLegacy:
		return "缺陷B：占位行(空响应)被两态读路径当作有结果读走"
	case implSkeleton:
		return "缺陷A：修复前 4f9c980 算法，无占位、锁外执行业务"
	default:
		return "修复：占位/有结果/已过期三态状态机 + 等待合并 + 占位超时"
	}
}

func newRunner(impl string) idemRunner {
	switch impl {
	case implLegacy:
		return newLegacyTwoState(resultTTL)
	case implSkeleton:
		return newSkeletonCheckAct(resultTTL)
	default:
		return idem.NewConfig(idem.Config{ResultTTL: resultTTL, PendingTTL: pendingTTL})
	}
}

// businessFn 构造模拟业务：两步台账记录，步间睡眠撑开占位窗口。
// attempt 计数器在同一轮的 C 个调用间共享，用于核对真实执行次数。
func businessFn(lg *Ledger, impl string, level, round int, key string, attempt *int64) func() *model.Resp {
	return func() *model.Resp {
		a := atomic.AddInt64(attempt, 1)
		lg.Add(LedgerRec{Impl: impl, Level: level, Round: round, Key: key, Attempt: int(a), Step: "reserve"})
		time.Sleep(stepDelay)
		lg.Add(LedgerRec{Impl: impl, Level: level, Round: round, Key: key, Attempt: int(a), Step: "settle"})
		time.Sleep(stepDelay)
		return &model.Resp{Code: 200, Body: []byte("paid-" + key)}
	}
}

// runMatrix 顺序跑全部 3×4 个单元；单元内各轮顺序、轮内 C 个请求屏障并发。
func runMatrix(cfg *ConfigSnapshot, lg *Ledger) ([]*Cell, []TaggedReq) {
	var cells []*Cell
	var reqs []TaggedReq
	for _, impl := range []string{implLegacy, implSkeleton, implFixed} {
		for _, c := range cfg.Levels {
			cell, rr := runCell(impl, c, cfg.Rounds, lg)
			cells = append(cells, cell)
			reqs = append(reqs, rr...)
		}
	}
	return cells, reqs
}

func runCell(impl string, c, rounds int, lg *Ledger) (*Cell, []TaggedReq) {
	runner := newRunner(impl)
	cell := &Cell{
		Impl:                 impl,
		ImplDesc:             implDesc(impl),
		Level:                c,
		Rounds:               rounds,
		ExpectedEmpty:        0,
		ExpectedBusinessRuns: rounds,
		PredictedDefectEmpty: predictedEmpty(impl, c, rounds),
	}
	var reqs []TaggedReq

	for rd := 0; rd < rounds; rd++ {
		key := fmt.Sprintf("%s-C%d-R%d", impl, c, rd)
		var attempt int64
		fn := businessFn(lg, impl, c, rd, key, &attempt)

		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make([]TaggedReq, c)
		for i := 0; i < c; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start // 屏障：C 个请求同时冲击同一个键
				resp, hit := runner.Do(key, fn)
				results[i] = classify(impl, c, rd, i, resp, hit)
			}(i)
		}
		close(start)
		wg.Wait()

		rs := RoundStat{Round: rd, Requests: c}
		for _, t := range results {
			reqs = append(reqs, t)
			cell.Requests++
			switch {
			case t.Empty:
				cell.EmptyResponses++
				rs.Empty++
				rs.EmptyCodes = append(rs.EmptyCodes, t.Code)
			case t.Code == 200 && t.Body == "paid-"+key:
				cell.OkResponses++
				rs.Ok++
			default:
				cell.OtherResponses++
				rs.Other++
			}
			if t.HitCache {
				cell.CacheHits++
			}
		}
		rs.BusinessSettle = lg.CountStepByKey(key, "settle")
		cell.PerRound = append(cell.PerRound, rs)
	}

	cell.BusinessRuns = lg.Count(impl, c, "settle")
	cell.ReserveSteps = lg.Count(impl, c, "reserve")
	cell.CompensateSteps = lg.Count(impl, c, "compensate")
	cell.EmptyDeviation = cell.EmptyResponses - cell.ExpectedEmpty
	cell.EmptyVsPrediction = cell.EmptyResponses - cell.PredictedDefectEmpty
	cell.BusinessDeviation = cell.BusinessRuns - cell.ExpectedBusinessRuns
	return cell, reqs
}

// predictedEmpty 给出缺陷基线在理想调度下的空响应预测：
// 每轮 1 个 owner 拿真实结果，其余 C-1 个在占位窗口读到空响应。
func predictedEmpty(impl string, c, rounds int) int {
	if impl == implLegacy {
		return rounds * (c - 1)
	}
	return 0
}
