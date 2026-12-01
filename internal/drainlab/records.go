package drainlab

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

// GatewayRecordFile 是网关记录 JSONL 的固定文件名。
const GatewayRecordFile = "gateway-records.jsonl"

// GatewayCSVFile 是网关记录的 CSV 扁平表。
const GatewayCSVFile = "gateway-records.csv"

// WriteGatewayRecords 把四组反序回放记录写成网关侧台账（JSONL + CSV）。
// 这些记录是「网关看到的事实」：每条请求的到达时刻、挂起时长与终态。
func WriteGatewayRecords(dir string, records []Record) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	jf, err := os.Create(filepath.Join(dir, GatewayRecordFile))
	if err != nil {
		return err
	}
	enc := json.NewEncoder(jf)
	enc.SetEscapeHTML(false)
	for _, rec := range records {
		if err := enc.Encode(rec); err != nil {
			jf.Close()
			return err
		}
	}
	if err := jf.Close(); err != nil {
		return err
	}

	cf, err := os.Create(filepath.Join(dir, GatewayCSVFile))
	if err != nil {
		return err
	}
	defer cf.Close()
	w := csv.NewWriter(cf)
	header := []string{"group_id", "policy", "id", "kind", "story_ms", "arrive_rel_ms",
		"hold_ms", "complete_rel_ms", "deadline_rel_ms", "outcome", "cut_reason", "note"}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, r := range records {
		row := []string{
			r.GroupID, r.Policy, r.ID, string(r.Kind),
			strconv.FormatInt(r.StoryMS, 10), strconv.FormatInt(r.ArriveRelMS, 10),
			strconv.FormatInt(r.HoldMS, 10), strconv.FormatInt(r.CompleteRelMS, 10),
			strconv.FormatInt(r.DeadlineRelMS, 10), string(r.Outcome), r.CutReason, r.Note,
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

// ReadGatewayRecords 回读 JSONL 网关记录（核对流程必须经过落盘记录，而不是直接用内存对象）。
func ReadGatewayRecords(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var records []Record
	dec := json.NewDecoder(f)
	for dec.More() {
		var r Record
		if err := dec.Decode(&r); err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, nil
}

// WriteGroupsCSV 写四组核对总表 CSV。
func WriteGroupsCSV(dir string, rs []GroupReconcile) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(dir, GroupsCSVFile))
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := []string{"group", "poll_s", "cap_s",
		"gw_served", "gw_cut_missed", "gw_refused",
		"analytic_cut", "check_delta",
		"counter_long_inflight_at_t0", "count_deviation_gw_minus_counter",
		"correct_same_cap_cut", "correct_derived_bound_cut", "derived_bound_s"}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, g := range rs {
		row := []string{
			g.Group.ID,
			strconv.FormatInt(g.Group.PollMS/1000, 10),
			strconv.FormatInt(g.Group.CapMS/1000, 10),
			strconv.Itoa(g.Buggy.Served),
			strconv.Itoa(g.Buggy.CutGateway),
			strconv.Itoa(g.Buggy.Refused),
			strconv.Itoa(g.Buggy.AnalyticCut),
			strconv.Itoa(g.Buggy.CheckDelta),
			strconv.Itoa(g.Buggy.CounterLongInflight),
			strconv.Itoa(g.Buggy.CountDeviation),
			strconv.Itoa(g.CorrectCap.Cut),
			strconv.Itoa(g.CorrectBound.Cut),
			strconv.FormatInt(g.CorrectBound.BoundMS/1000, 10),
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

// GroupsCSVFile 是四组核对总表文件名。
const GroupsCSVFile = "groups.csv"

// SortedGroupIDs 仅为稳定输出辅助。
func SortedGroupIDs(rs []GroupReconcile) []string {
	ids := make([]string, 0, len(rs))
	for _, g := range rs {
		ids = append(ids, g.Group.ID)
	}
	sort.Strings(ids)
	return ids
}
