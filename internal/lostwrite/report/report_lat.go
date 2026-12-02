package report

import (
	"fmt"
	"strings"

	"gosvc/internal/lostwrite/analyze"
	"gosvc/internal/lostwrite/run"
)

// writeLatencyRows 把四张可编辑表在同一 (并发,协议) 下的延迟样本合并后渲染。
func writeLatencyRows(b *strings.Builder, exp *run.Experiment) {
	editable := map[string]bool{}
	for _, t := range exp.Tables {
		if t.Editable {
			editable[t.Table] = true
		}
	}

	for _, n := range exp.Cfg.Concurrency {
		for _, proto := range []string{run.ProtoNoVersion, run.ProtoVersioned} {
			var pooled []int64
			txns, retries := 0, 0
			for _, m := range exp.Metrics {
				if m.Table == "op_log" || m.Concurrency != n || m.Protocol != proto {
					continue
				}
				txns += m.Txns
				retries += m.Retries
				pooled = append(pooled, exp.Latency[run.SampleKey(m.Table, n, proto)]...)
			}
			rate := 0.0
			if txns > 0 {
				rate = float64(retries) / float64(txns)
			}
			var mean float64
			var sum int64
			for _, v := range pooled {
				sum += v
			}
			if len(pooled) > 0 {
				mean = float64(sum) / float64(len(pooled))
			}
			protoCN := map[string]string{
				run.ProtoNoVersion: "不带版本",
				run.ProtoVersioned: "带版本+重试",
			}[proto]
			fmt.Fprintf(b, "| %d | %s | %d | %d | %.2f | %d | %d | %d | %d | %.0f |\n",
				n, protoCN, txns, retries, rate,
				analyze.Percentile(pooled, 0.50),
				analyze.Percentile(pooled, 0.95),
				analyze.Percentile(pooled, 0.99),
				analyze.Percentile(pooled, 1.0),
				mean)
		}
	}
}
