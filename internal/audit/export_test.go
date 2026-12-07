package audit

import (
	"bytes"
	"encoding/csv"
	"strings"
	"testing"
	"time"
)

func TestExportCSVSortedByEntityThenSeq(t *testing.T) {
	base := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	records := []Record{
		// 故意乱序、乱实体、乱时间戳输入。
		{EventID: "e3", EntityType: "order", EntityID: "b", Seq: 2, OccurredAt: base.Add(3 * time.Second), Action: "ship"},
		{EventID: "e1", EntityType: "order", EntityID: "a", Seq: 2, OccurredAt: base.Add(2 * time.Second), Action: "ship"},
		{EventID: "e0", EntityType: "invoice", EntityID: "a", Seq: 1, OccurredAt: base.Add(9 * time.Second), Action: "issue"},
		{EventID: "e2", EntityType: "order", EntityID: "a", Seq: 1, OccurredAt: base.Add(1 * time.Second), Action: "pay"},
		{EventID: "e4", EntityType: "order", EntityID: "b", Seq: 1, OccurredAt: base.Add(0 * time.Second), Action: "pay"},
	}
	var buf bytes.Buffer
	if err := ExportCSV(&buf, records); err != nil {
		t.Fatal(err)
	}
	cr := csv.NewReader(&buf)
	all, err := cr.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	got := [][2]string{}
	for _, row := range all[1:] { // 跳表头
		got = append(got, [2]string{row[1] + "/" + row[2], row[3]})
	}
	want := [][2]string{
		{"invoice/a", "1"},
		{"order/a", "1"},
		{"order/a", "2"},
		{"order/b", "1"},
		{"order/b", "2"},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 行排序不对：got %v want %v", i, got[i], want[i])
		}
	}
}

func TestExportJSONLOneRecordPerLine(t *testing.T) {
	records := []Record{
		{EventID: "x", EntityType: "order", EntityID: "a", Seq: 1, OccurredAt: time.Now().UTC(), Action: "pay"},
		{EventID: "y", EntityType: "order", EntityID: "a", Seq: 2, OccurredAt: time.Now().UTC(), Action: "ship"},
	}
	var buf bytes.Buffer
	if err := ExportJSONL(&buf, records); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"Seq":1`) || !strings.Contains(lines[1], `"Seq":2`) {
		t.Fatalf("JSONL 内容不对：%q", buf.String())
	}
}

func TestLessAndSortStable(t *testing.T) {
	rs := []Record{
		{EntityType: "order", EntityID: "a", Seq: 2},
		{EntityType: "order", EntityID: "a", Seq: 1},
	}
	if !Less(rs[1], rs[0]) || Less(rs[0], rs[1]) {
		t.Fatal("Less 比较方向不对")
	}
	SortRecords(rs)
	if rs[0].Seq != 1 {
		t.Fatal("排序结果不对")
	}
}
