package mask

import (
	"fmt"
	"sort"
	"strings"
)

// Finding 是一条残留明文：字段、位置（日志行号，1 起）、条数与期望的偏差。
type Finding struct {
	Field string
	Lines []int
	Count int
	Want  int
}

func (f Finding) String() string {
	return fmt.Sprintf("field=%s lines=%v count=%d want=%d deviation=%+d",
		f.Field, f.Lines, f.Count, f.Want, f.Count-f.Want)
}

// GroupOf 返回字段所属分组（A/B/C/D），未分组的字段返回空串。
func GroupOf(field string) string {
	for _, g := range []struct {
		name   string
		fields []string
	}{
		{"A", GroupA}, {"B", GroupB}, {"C", GroupC}, {"D", GroupD},
	} {
		for _, f := range g.fields {
			if f == field {
				return g.name
			}
		}
	}
	return ""
}

// Sample 逐行扫描落盘日志，按四组统计 fixture 明文的命中条数。
// fixtures 是字段 → 明文样本值。A、B 两组期望为 0，命中即残留，写进 findings。
func Sample(logText []byte, fixtures map[string][]string) (counts map[string]int, findings []Finding) {
	counts = map[string]int{"A": 0, "B": 0, "C": 0, "D": 0}
	type hit struct {
		lines []int
		count int
	}
	hits := map[string]*hit{}
	for i, line := range strings.Split(string(logText), "\n") {
		if line == "" {
			continue
		}
		for field, vals := range fixtures {
			if GroupOf(field) == "" {
				continue
			}
			for _, v := range vals {
				if v == "" {
					continue
				}
				n := strings.Count(line, v)
				if n == 0 {
					continue
				}
				counts[GroupOf(field)] += n
				h := hits[field]
				if h == nil {
					h = &hit{}
					hits[field] = h
				}
				h.lines = append(h.lines, i+1)
				h.count += n
			}
		}
	}
	for _, f := range append(append([]string{}, GroupA...), GroupB...) {
		if h := hits[f]; h != nil {
			findings = append(findings, Finding{Field: f, Lines: h.lines, Count: h.count, Want: 0})
		}
	}
	sort.Slice(findings, func(i, j int) bool { return findings[i].Field < findings[j].Field })
	return counts, findings
}
