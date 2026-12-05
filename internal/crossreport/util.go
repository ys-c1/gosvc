package crossreport

import (
	"runtime"
	"time"
)

func runtimeVersionImpl() string { return runtime.Version() }

func runtimeNumCPU() int { return runtime.NumCPU() }

// nowMs 返回当前 Unix 毫秒（float，仅用于批次墙钟汇总）。
func nowMs() float64 { return float64(time.Now().UnixMilli()) }
