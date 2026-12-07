// 错序核对：用确定性仿真复现“并发写同一实体”的审计落库，分别按
//   - 无序号版：(entity, occurred_at, 落库顺序) 排序——现状
//   - 带序号版：(entity, seq) 排序——本方案
//
// 与真实发生顺序（true seq）比对，统计逆序对与受影响行数。
//
// 仿真固定随机种子，结果可复现；逐行数据另导出 CSV，可用 LoadCSV/CountAmbiguous
// 对真实导出文件做同样核对。
package audit

import (
	"encoding/csv"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"time"
)

// SimConfig 描述一次并发写仿真。
type SimConfig struct {
	Entities        int           // 实体数
	EventsPerEntity int           // 每个实体的事件数
	JitterTicks     int64         // 时间戳抖动：occurred = 逻辑时刻 + 均匀[-J,J] 个 tick
	Tick            time.Duration // 时钟分辨率（一个 tick 的物理时长）
	Burst           int           // 同实体并发突发大小，突发内落库顺序随机重排
	Seed            int64
}

// DefaultSimConfig 是“热点实体 + 毫秒时钟 + 轻微时钟抖动”的温和画像。
// 该档位实测受影响行占比约 22%，与线上观测到的两成二错序同档（种子固定，可复现）。
func DefaultSimConfig() SimConfig {
	return SimConfig{
		Entities:        200,
		EventsPerEntity: 120,
		JitterTicks:     1,
		Tick:            time.Millisecond,
		Burst:           1,
		Seed:            20261208,
	}
}

// SimRow 是一条仿真事件。TrueSeq 是真实发生顺序（对账基准），
// Seq 是带序号版会写入的单调序号，StoredIndex 是物理落库先后。
type SimRow struct {
	EntityType  string
	EntityID    string
	TrueSeq     int64
	Seq         int64
	OccurredAt  time.Time
	StoredIndex int
}

// InversionStat 是一种排序方案相对真实顺序的错序统计。
type InversionStat struct {
	InversionPairs int     // 逆序对数：排序后排在前面的事件实际更晚发生
	TotalPairs     int     // 同实体内可比较的事件对总数
	AffectedRows   int     // 至少参与一个逆序对的行数
	PairRate       float64 // InversionPairs / TotalPairs
	RowRate        float64 // AffectedRows / 总行数
}

// DisorderReport 对照两版方案。
type DisorderReport struct {
	TotalRows int
	Entities  int
	NoSeq     InversionStat
	WithSeq   InversionStat
}

var simEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Simulate 按配置生成并发写事件。
func Simulate(cfg SimConfig) []SimRow {
	rng := rand.New(rand.NewSource(cfg.Seed))
	var rows []SimRow
	stored := 0
	for e := 0; e < cfg.Entities; e++ {
		et, eid := "order", "E"+strconv.Itoa(e)
		// 逻辑时刻 1..N，逐事件加抖动得到被观测到的 occurred_at。
		ticks := make([]int64, cfg.EventsPerEntity)
		for i := range ticks {
			base := int64(i + 1)
			jitter := int64(0)
			if cfg.JitterTicks > 0 {
				jitter = rng.Int63n(2*cfg.JitterTicks+1) - cfg.JitterTicks
			}
			t := base + jitter
			if t < 1 {
				t = 1
			}
			ticks[i] = t
		}
		// 落库顺序：突发块内部随机重排，块之间保持先后。
		storageOrder := make([]int, cfg.EventsPerEntity)
		for i := range storageOrder {
			storageOrder[i] = i
		}
		for start := 0; start < cfg.EventsPerEntity; start += cfg.Burst {
			end := start + cfg.Burst
			if end > cfg.EventsPerEntity {
				end = cfg.EventsPerEntity
			}
			rng.Shuffle(end-start, func(i, j int) {
				storageOrder[start+i], storageOrder[start+j] =
					storageOrder[start+j], storageOrder[start+i]
			})
		}
		storedAt := make([]int, cfg.EventsPerEntity)
		for pos, logical := range storageOrder {
			storedAt[logical] = pos
		}

		for i := 0; i < cfg.EventsPerEntity; i++ {
			rows = append(rows, SimRow{
				EntityType:  et,
				EntityID:    eid,
				TrueSeq:     int64(i + 1),
				Seq:         int64(i + 1), // 带序号版：序号严格跟随真实发生顺序
				OccurredAt:  simEpoch.Add(time.Duration(ticks[i]) * cfg.Tick),
				StoredIndex: stored + storedAt[i],
			})
		}
		stored += cfg.EventsPerEntity
	}
	return rows
}

// OrderNoSeq 复现现状：只按时间戳排，打平时退回物理落库顺序。
func OrderNoSeq(rows []SimRow) []SimRow {
	out := append([]SimRow(nil), rows...)
	sortSimRows(out, func(a, b SimRow) bool {
		if a.EntityKey() != b.EntityKey() {
			return a.EntityKey() < b.EntityKey()
		}
		if !a.OccurredAt.Equal(b.OccurredAt) {
			return a.OccurredAt.Before(b.OccurredAt)
		}
		return a.StoredIndex < b.StoredIndex
	})
	return out
}

// OrderWithSeq 按本方案排序：实体分区 + 实体内单调序号。
func OrderWithSeq(rows []SimRow) []SimRow {
	out := append([]SimRow(nil), rows...)
	sortSimRows(out, func(a, b SimRow) bool {
		if a.EntityKey() != b.EntityKey() {
			return a.EntityKey() < b.EntityKey()
		}
		return a.Seq < b.Seq
	})
	return out
}

// EntityKey 与 Record.EntityKey 同构。
func (r SimRow) EntityKey() string { return r.EntityType + "\x00" + r.EntityID }

// Evaluate 统计给定排序结果相对 TrueSeq 的逆序情况。
func Evaluate(ordered []SimRow) InversionStat {
	perEntity := map[string][]int64{}
	var entityOrder []string
	for _, r := range ordered {
		k := r.EntityKey()
		if _, ok := perEntity[k]; !ok {
			entityOrder = append(entityOrder, k)
		}
		perEntity[k] = append(perEntity[k], r.TrueSeq)
	}

	stat := InversionStat{}
	tainted := map[string]map[int64]bool{}
	for _, k := range entityOrder {
		seq := perEntity[k]
		n := len(seq)
		stat.TotalPairs += n * (n - 1) / 2
		for i := 0; i < n; i++ {
			for j := i + 1; j < n; j++ {
				if seq[i] > seq[j] {
					stat.InversionPairs++
					if tainted[k] == nil {
						tainted[k] = map[int64]bool{}
					}
					tainted[k][seq[i]] = true
					tainted[k][seq[j]] = true
				}
			}
		}
	}
	for _, m := range tainted {
		stat.AffectedRows += len(m)
	}
	stat.PairRate = safeRate(stat.InversionPairs, stat.TotalPairs)
	stat.RowRate = safeRate(stat.AffectedRows, len(ordered))
	return stat
}

// Compare 一次跑出两版方案的对照报告。
func Compare(cfg SimConfig) DisorderReport {
	rows := Simulate(cfg)
	return DisorderReport{
		TotalRows: len(rows),
		Entities:  cfg.Entities,
		NoSeq:     Evaluate(OrderNoSeq(rows)),
		WithSeq:   Evaluate(OrderWithSeq(rows)),
	}
}

func safeRate(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

// sortSimRows 稳定排序，避免排序本身制造额外的顺序扰动。
func sortSimRows(rows []SimRow, less func(a, b SimRow) bool) {
	sort.SliceStable(rows, func(i, j int) bool { return less(rows[i], rows[j]) })
}

// WriteSimCSV 把仿真事件按“落库顺序”导出成审计 CSV，
// withSeq=false 时 seq 列留空（模拟缺字段的旧表），供 LoadCSV 核对。
func WriteSimCSV(path string, rows []SimRow, withSeq bool) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	cw := csv.NewWriter(f)
	if err := cw.Write(csvHeader); err != nil {
		return err
	}
	// 按物理落库顺序输出，模拟真实审计表的原始排列。
	out := append([]SimRow(nil), rows...)
	sortSimRows(out, func(a, b SimRow) bool { return a.StoredIndex < b.StoredIndex })
	for _, r := range out {
		seq := ""
		if withSeq {
			seq = strconv.FormatInt(r.Seq, 10)
		}
		if err := cw.Write([]string{
			"evt-" + strconv.FormatInt(r.TrueSeq, 10) + "-" + r.EntityID,
			r.EntityType,
			r.EntityID,
			seq,
			r.OccurredAt.Format(timeLayout),
			"u", "update", "",
		}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}
