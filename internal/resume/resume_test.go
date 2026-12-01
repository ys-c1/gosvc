package resume

import (
	"bytes"
	"testing"
)

// 引理 1：无落地标记（g=0）时，重复条数 = 崩溃前已处理的全部行数。
// 引理 2：有标记时，D = k mod g，且 0 <= D <= g-1。
func TestSimulateDuplicatesMatchTheory(t *testing.T) {
	p := Params{Rate: 10, DurationSec: 100, CrashLine: 417} // N=1000, k=417
	for _, tc := range []struct {
		g    int64
		want int64
	}{
		{0, 417}, // 不落地：全部重跑
		{1, 0},   // 每行都落地：零重复
		{10, 7},  // 417 mod 10
		{100, 17},
		{1000, 417}, // 崩溃在第一个标记之前：等同于没落地
	} {
		p.Granularity = tc.g
		var buf bytes.Buffer
		st := Simulate(&buf, p)
		if st.Duplicates != tc.want {
			t.Errorf("g=%d: duplicates=%d, want %d", tc.g, st.Duplicates, tc.want)
		}
		if st.Duplicates < 0 || (tc.g > 0 && st.Duplicates > tc.g-1) {
			t.Errorf("g=%d: duplicates=%d out of bound [0, %d]", tc.g, st.Duplicates, tc.g-1)
		}
		// 逐条核对：日志里数出来的重复必须等于模拟统计。
		vs, err := Verify(&buf)
		if err != nil {
			t.Fatalf("g=%d: verify: %v", tc.g, err)
		}
		if vs.Duplicates != st.Duplicates {
			t.Errorf("g=%d: log verify=%d, sim=%d", tc.g, vs.Duplicates, st.Duplicates)
		}
		if vs.Lines != st.WrittenLines {
			t.Errorf("g=%d: log lines=%d, sim written=%d", tc.g, vs.Lines, st.WrittenLines)
		}
		if vs.Run1 != p.CrashLine {
			t.Errorf("g=%d: run1=%d, want %d", tc.g, vs.Run1, p.CrashLine)
		}
	}
}

// 续跑起点必须是最后一个落地标记 m = k - k mod g。
func TestResumeFromLastMarker(t *testing.T) {
	p := Params{Rate: 1, DurationSec: 1000, Granularity: 100, CrashLine: 417}
	var buf bytes.Buffer
	st := Simulate(&buf, p)
	if st.ResumeFrom != 400 {
		t.Errorf("resumeFrom=%d, want 400", st.ResumeFrom)
	}
	if st.Duplicates != 17 {
		t.Errorf("duplicates=%d, want 17", st.Duplicates)
	}
}

// 写入放大：完整跑一遍的标记写次数 W = N/g，随 g 单调下降。
func TestCheckpointWrites(t *testing.T) {
	p := Params{Rate: 1, DurationSec: 1000, Granularity: 10, CrashLine: 417}
	var buf bytes.Buffer
	st := Simulate(&buf, p)
	if st.CheckpointWrites != 100 { // 崩溃前 41 次 + 续跑 59 次 = N/g
		t.Errorf("checkpointWrites=%d, want 100", st.CheckpointWrites)
	}
}
