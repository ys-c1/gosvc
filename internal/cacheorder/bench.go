package cacheorder

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// BenchWorkload 描述一条带注入延迟的操作路径。延迟取 DES 延迟画像的代表均值，
// 用真实 time.Sleep 模拟 RPC 占用，从而在真实调度器下测量并发与全局串行化的吞吐差。
type BenchWorkload struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	LatencyMS float64 `json:"latency_ms"` // 单次操作临界区总延迟
	steps     []time.Duration
}

// BenchWorkloads 是三条代表性路径。
func BenchWorkloads() []BenchWorkload {
	return []BenchWorkload{
		{
			ID: "read_hit", Name: "读命中（仅缓存 GET 1.5ms）",
			LatencyMS: 1.5, steps: []time.Duration{1500 * time.Microsecond},
		},
		{
			ID: "read_miss", Name: "读未命中（GET1.5 + DB读3.5 + SET2 = 7ms）",
			LatencyMS: 7.0, steps: []time.Duration{1500 * time.Microsecond, 3500 * time.Microsecond, 2000 * time.Microsecond},
		},
		{
			ID: "write_g2", Name: "G2 写路径（DB写5 + 删缓存1.5 = 6.5ms）",
			LatencyMS: 6.5, steps: []time.Duration{5 * time.Millisecond, 1500 * time.Microsecond},
		},
	}
}

// BenchRow 是一个（负载 × 并发 × 模式）的吞吐测量结果。
type BenchRow struct {
	WorkloadID         string  `json:"workload_id"`
	WorkloadName       string  `json:"workload_name"`
	Concurrency        int     `json:"concurrency"`
	Mode               string  `json:"mode"` // concurrent | serialized_global_lock
	Ops                int64   `json:"ops"`
	WallSeconds        float64 `json:"wall_seconds"`
	OpsPerSec          float64 `json:"ops_per_sec"`
	LatencyMS          float64 `json:"latency_ms"`
	SerialCapOpsPerSec float64 `json:"serial_cap_ops_per_sec"` // 1000/L 的理论上界
}

// RunThroughputBench 对每条负载在 C=10/1000 下分别跑
// “无锁并发”与“全局互斥串行（读写整段持锁）”两种模式，每个单元持续 dur。
//
// 注意：这是带固定注入延迟的模型化基准，数字用于量化串行化上界与塌缩比例，
// 不是某台生产机器的性能基准；sleep 粒度会带来少量偏差。
func RunThroughputBench(dur time.Duration) []BenchRow {
	rows := make([]BenchRow, 0, 24)
	for _, wl := range BenchWorkloads() {
		cap := 1000.0 / wl.LatencyMS
		for _, c := range []int{10, 1000} {
			for _, mode := range []string{"concurrent", "serialized_global_lock"} {
				ops, wall := runBenchCell(wl, c, mode, dur)
				rows = append(rows, BenchRow{
					WorkloadID: wl.ID, WorkloadName: wl.Name, Concurrency: c, Mode: mode,
					Ops: ops, WallSeconds: wall.Seconds(), OpsPerSec: float64(ops) / wall.Seconds(),
					LatencyMS: wl.LatencyMS, SerialCapOpsPerSec: cap,
				})
			}
		}
	}
	return rows
}

func runBenchCell(wl BenchWorkload, c int, mode string, dur time.Duration) (int64, time.Duration) {
	var (
		ops  atomic.Int64
		lock sync.Mutex
		wg   sync.WaitGroup
		stop = make(chan struct{})
	)
	start := time.Now()
	deadline := time.AfterFunc(dur, func() { close(stop) })
	for i := 0; i < c; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if mode == "serialized_global_lock" {
					// 把“读写都串行化”落到整段操作持全局锁，包含所有 RPC 等待。
					lock.Lock()
					for _, s := range wl.steps {
						time.Sleep(s)
					}
					lock.Unlock()
				} else {
					for _, s := range wl.steps {
						time.Sleep(s)
					}
				}
				ops.Add(1)
			}
		}()
	}
	wg.Wait()
	deadline.Stop()
	wall := time.Since(start)
	return ops.Load(), wall
}

// BenchCollapse 计算每个（负载,并发）下串行相对并发的吞吐塌缩比例（百分比）。
type BenchCollapse struct {
	WorkloadID  string  `json:"workload_id"`
	Concurrency int     `json:"concurrency"`
	Concurrent  float64 `json:"concurrent_ops_per_sec"`
	Serialized  float64 `json:"serialized_ops_per_sec"`
	SerialCap   float64 `json:"serial_cap_ops_per_sec"`
	CollapsePct float64 `json:"collapse_pct"` // (1 - serial/concurrent)*100
	VsCapPct    float64 `json:"serial_vs_cap_pct"`
}

// BenchCollapseFromRows 汇总塌缩比例。
func BenchCollapseFromRows(rows []BenchRow) []BenchCollapse {
	idx := map[string]BenchRow{}
	for _, r := range rows {
		idx[fmt.Sprintf("%s|%d|%s", r.WorkloadID, r.Concurrency, r.Mode)] = r
	}
	var out []BenchCollapse
	for _, wl := range BenchWorkloads() {
		for _, c := range []int{10, 1000} {
			con := idx[fmt.Sprintf("%s|%d|concurrent", wl.ID, c)]
			ser := idx[fmt.Sprintf("%s|%d|serialized_global_lock", wl.ID, c)]
			bc := BenchCollapse{
				WorkloadID: wl.ID, Concurrency: c,
				Concurrent: con.OpsPerSec, Serialized: ser.OpsPerSec, SerialCap: ser.SerialCapOpsPerSec,
			}
			if con.OpsPerSec > 0 {
				bc.CollapsePct = (1 - ser.OpsPerSec/con.OpsPerSec) * 100
			}
			if ser.SerialCapOpsPerSec > 0 {
				bc.VsCapPct = ser.OpsPerSec / ser.SerialCapOpsPerSec * 100
			}
			out = append(out, bc)
		}
	}
	return out
}
