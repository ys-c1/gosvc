// 审计导出与对账排序：导出统一按 (entity_type, entity_id, seq) 排序，
// 对账双方拿到的是同一条全序，不会因各自落库顺序不同而错行。
package audit

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"time"
)

// CSV 表头，seq 列就是对账排序键；无序号的旧数据该列为空串。
var csvHeader = []string{
	"event_id", "entity_type", "entity_id", "seq", "occurred_at",
	"actor", "action", "extra",
}

const timeLayout = time.RFC3339Nano

// ExportCSV 把记录按排序键稳定排序后写 CSV。调用方负责 Close。
func ExportCSV(w io.Writer, rs []Record) error {
	SortRecords(rs)
	cw := csv.NewWriter(w)
	if err := cw.Write(csvHeader); err != nil {
		return err
	}
	for _, r := range rs {
		row := []string{
			r.EventID,
			r.EntityType,
			r.EntityID,
			strconv.FormatInt(r.Seq, 10),
			r.OccurredAt.Format(timeLayout),
			r.Actor,
			r.Action,
			encodeExtra(r.Extra),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// ExportJSONL 写 JSON Lines，一行一条，同样先按排序键排序。
func ExportJSONL(w io.Writer, rs []Record) error {
	SortRecords(rs)
	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	for _, r := range rs {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return bw.Flush()
}

// ExportCSVFile 直接落文件，方便对账任务定时导出。
func ExportCSVFile(path string, rs []Record) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return ExportCSV(f, rs)
}

// ThinRow 是核对错序用的瘦行：HasSeq=false 说明这条审计缺排序字段。
type ThinRow struct {
	Line       int
	EntityType string
	EntityID   string
	Seq        int64
	HasSeq     bool
	OccurredAt time.Time
}

// LoadCSV 读回审计 CSV，兼容没有 seq 列的旧文件。
func LoadCSV(path string) ([]ThinRow, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	cr := csv.NewReader(f)
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, false, err
	}
	idx := indexHeader(header)
	hasSeqCol := idx["seq"] >= 0

	var rows []ThinRow
	line := 1
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false, err
		}
		line++
		row := ThinRow{Line: line, HasSeq: false}
		if i := idx["entity_type"]; i >= 0 && i < len(rec) {
			row.EntityType = rec[i]
		}
		if i := idx["entity_id"]; i >= 0 && i < len(rec) {
			row.EntityID = rec[i]
		}
		if i := idx["seq"]; i >= 0 && i < len(rec) && rec[i] != "" {
			if n, err := strconv.ParseInt(rec[i], 10, 64); err == nil {
				row.Seq = n
				row.HasSeq = true
			}
		}
		if i := idx["occurred_at"]; i >= 0 && i < len(rec) && rec[i] != "" {
			if t, err := time.Parse(timeLayout, rec[i]); err == nil {
				row.OccurredAt = t
			}
		}
		rows = append(rows, row)
	}
	return rows, hasSeqCol, nil
}

func indexHeader(header []string) map[string]int {
	idx := map[string]int{}
	for i, h := range header {
		idx[h] = i
	}
	return idx
}

// CountAmbiguous 统计“无序号数据按时间戳排序时无法定序”的行数：
// 同一实体内发生时刻相同的行（时间戳打平），任意两行的先后都不可证。
// 这是缺字段场景下不依赖真实发生顺序也能给出的硬下界。
func CountAmbiguous(rows []ThinRow) int {
	type ent struct {
		et, eid string
	}
	type cell struct {
		ent
		at time.Time
	}
	groups := map[cell]int{}
	for _, r := range rows {
		if r.HasSeq {
			continue
		}
		groups[cell{ent{r.EntityType, r.EntityID}, r.OccurredAt}]++
	}
	bad := 0
	for _, n := range groups {
		if n > 1 {
			bad += n
		}
	}
	return bad
}

func encodeExtra(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}
