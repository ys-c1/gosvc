package export

import (
	"bytes"
	"io"
	"testing"
)

func cloneTask(name string, rows, rowBytes int) Task {
	return Task{Name: name, Rows: rows, RowBytes: rowBytes}
}

func collect(t *testing.T, fn func(Sink) (Stats, error)) ([]byte, Stats) {
	t.Helper()
	var w bytes.Buffer
	st, err := fn(&w)
	if err != nil {
		t.Fatalf("运行失败: %v", err)
	}
	return w.Bytes(), st
}

// 两条路径必须产出完全相同的字节流，否则流式就是换了一种格式。
func TestBufferedStreamEquivalent(t *testing.T) {
	for _, tc := range []struct {
		rows, rb int
		chunk    int
	}{
		{1, 200, 32 << 10},
		{7, 200, 32 << 10},
		{100, 200, 64},   // 块比行小，强制跨行拆分
		{257, 13, 100},   // 非整齐切分
		{10000, 5, 4096}, // 行很短、行号位数占满行
	} {
		task := cloneTask("eq", tc.rows, tc.rb)
		want, _ := collect(t, func(s Sink) (Stats, error) { return Buffered(task, s, nil) })
		got, _ := collect(t, func(s Sink) (Stats, error) { return Stream(task, tc.chunk, s, nil) })
		if !bytes.Equal(want, got) {
			t.Fatalf("rows=%d rb=%d chunk=%d 两条路径字节不同：len %d vs %d", tc.rows, tc.rb, tc.chunk, len(want), len(got))
		}
	}
}

func TestStreamChunkSizeDoesNotChangeBytes(t *testing.T) {
	task := Task{Name: "chunk", Rows: 50, RowBytes: 200}
	var base []byte
	for i, chunk := range []int{4096, 1024, 256, 64} {
		w := &bytes.Buffer{}
		if _, err := Stream(task, chunk, w, nil); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			base = w.Bytes()
			continue
		}
		if !bytes.Equal(base, w.Bytes()) {
			t.Fatalf("chunk=%d 改变了字节流", chunk)
		}
	}
}

func TestSinkCallsFollowChunking(t *testing.T) {
	task := Task{Name: "calls", Rows: 20000, RowBytes: 200}
	st, err := Stream(task, 32<<10, &countingSink{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	total := task.ResultBytes() + int64(task.Rows) // 每行一个 '\n'
	want := int((total + int64(st.ChunkBytes) - 1) / int64(st.ChunkBytes))
	if st.SinkCalls != want {
		t.Fatalf("块数应为 ceil(%d/%d)=%d，实为 %d", total, st.ChunkBytes, want, st.SinkCalls)
	}
	if st.BytesOut != total {
		t.Fatalf("写出字节应为 %d，实为 %d", total, st.BytesOut)
	}
}

func TestBufferedSinkCallsIsOne(t *testing.T) {
	task := Task{Name: "one", Rows: 500, RowBytes: 200}
	st, err := Buffered(task, &countingSink{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.SinkCalls != 1 {
		t.Fatalf("缓冲路径应一次写出，实为 %d 次", st.SinkCalls)
	}
}

type countingSink struct{ bytes int64 }

func (c *countingSink) Write(p []byte) (int, error) { c.bytes += int64(len(p)); return len(p), nil }

// TestLabJobSetCardinality 核对 artifacts/export-lab/jobs.json 的 8 个任务：
// 必须流式的集合 S 恰好是“结果集（Rows×RowBytes）超过 32KiB 一块缓冲”的任务，
// 基数必须等于 6；两个边界任务（0 行、1 行×32000B）不进入集合。
func TestLabJobSetCardinality(t *testing.T) {
	buf := BufferLimitBytes
	jobs := []Task{
		{Name: "rows-0", Rows: 0, RowBytes: 200},
		{Name: "rows-10k-rb200", Rows: 10000, RowBytes: 200},
		{Name: "rows-100k-rb200", Rows: 100000, RowBytes: 200},
		{Name: "rows-200k-rb200", Rows: 200000, RowBytes: 200},
		{Name: "rows-1m-rb200", Rows: 1000000, RowBytes: 200},
		{Name: "rows-1m-rb100", Rows: 1000000, RowBytes: 100},
		{Name: "rows-1m-rb400", Rows: 1000000, RowBytes: 400},
		{Name: "rows-1-rb32000", Rows: 1, RowBytes: 32000}, // 32000 < 32768
	}
	wantSet := map[string]bool{
		"rows-10k-rb200": true, "rows-100k-rb200": true, "rows-200k-rb200": true,
		"rows-1m-rb200": true, "rows-1m-rb100": true, "rows-1m-rb400": true,
	}
	got := ClassifyTasks(jobs, buf)
	var streamSet []string
	for _, c := range got {
		want := c.ResultBytes > int64(buf)
		if c.MustStream != want {
			t.Fatalf("%s resultBytes=%d 判定错误: mustStream=%v want=%v", c.Task.Name, c.ResultBytes, c.MustStream, want)
		}
		if c.MustStream {
			if len(c.Stages) != 3 || c.Stages[0] != StageQuery || c.Stages[1] != StageEncode || c.Stages[2] != StageTransport {
				t.Fatalf("%s 应覆盖 query/encode/transport 三环节，实为 %v", c.Task.Name, c.Stages)
			}
			streamSet = append(streamSet, c.Task.Name)
			if !wantSet[c.Task.Name] {
				t.Fatalf("%s 不应进入必须流式集合", c.Task.Name)
			}
		} else if len(c.Stages) != 0 {
			t.Fatalf("%s 不必流式却给出环节 %v", c.Task.Name, c.Stages)
		}
	}
	if len(streamSet) != len(wantSet) {
		t.Fatalf("流式集合基数应为 %d，实为 %d: %v", len(wantSet), len(streamSet), streamSet)
	}
	for name := range wantSet {
		found := false
		for _, got := range streamSet {
			if got == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("缺少必须流式任务 %s；集合=%v", name, streamSet)
		}
	}
}

// 截止点由缓冲容量而非经验决定：163×200=32600 不超，164×200=32800 超过。
func TestBufferThresholdBoundary(t *testing.T) {
	buf := BufferLimitBytes
	if MustStream(Task{Rows: 163, RowBytes: 200}, buf) {
		t.Fatal("163×200=32600 <= 32768 不应判定流式")
	}
	if !MustStream(Task{Rows: 164, RowBytes: 200}, buf) {
		t.Fatal("164×200=32800 > 32768 应判定流式")
	}
	if MustStream(Task{Rows: 1, RowBytes: 32000}, buf) {
		t.Fatal("1×32000=32000 <= 32768 不应判定流式")
	}
	if !MustStream(Task{Rows: 1, RowBytes: 40000}, buf) {
		t.Fatal("1×40000=40000 > 32768 应判定流式")
	}
}

func TestStreamErrorStops(t *testing.T) {
	task := Task{Name: "err", Rows: 1000, RowBytes: 200}
	_, err := Stream(task, 1024, &failAfter{n: 3}, nil)
	if err != io.ErrClosedPipe {
		t.Fatalf("应在 sink 第 4 次写出失败时返回 io.ErrClosedPipe，实为 %v", err)
	}
}

type failAfter struct{ n, calls int }

func (f *failAfter) Write(p []byte) (int, error) {
	f.calls++
	if f.calls > f.n {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func TestZeroAndTinyRows(t *testing.T) {
	if _, err := Buffered(Task{Rows: 100, RowBytes: 1}, &countingSink{}, nil); err == nil {
		t.Fatal("RowBytes=1 应被拒绝")
	}
	if _, err := Stream(Task{Rows: 100, RowBytes: 1}, 1024, &countingSink{}, nil); err == nil {
		t.Fatal("RowBytes=1 应被拒绝")
	}
	st, _ := Stream(Task{Rows: 0, RowBytes: 200}, 1024, &countingSink{}, nil)
	if st.BytesOut != 0 || st.SinkCalls != 0 {
		t.Fatalf("0 行不应写出任何字节: %+v", st)
	}
}
