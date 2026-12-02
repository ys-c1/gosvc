// Package export 实现报表导出的两条路径与流式判定规则。
//
//   - Buffered：一次性查询全部行到内存（[][]byte），再序列化成完整响应体
//     （bytes.Buffer），最后整块写出。查询结果与序列化体同时存活，
//     内存峰值随 行数×每行字节数 线性增长，并带有约 4× 的结构/缓冲放大。
//   - Stream：逐行取数，序列化进固定大小的块缓冲，块满即写出；
//     单行超过块大小时跨块拷贝。任意时刻驻留内存的只有一个块缓冲加一行复用缓冲，
//     峰值与结果集总大小无关。
//
// 两条路径产出完全相同的字节流（见 export_test.go 的等价性测试）。
//
// 判定规则（与 artifacts/export-lab 的测量矩阵一致）：
//
//	结果集字节数 = Rows × RowBytes；当它超过“一块缓冲” BufferLimitBytes
//	（32 KiB，即流式块大小）时，该任务必须把 query / encode / transport
//	三个环节全部改为流式。
package export

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"time"
)

// BufferLimitBytes 是“一块缓冲”的容量，也是判定任务是否必须流式的阈值。
// 测量实验中 -chunk 的默认值同为 32768。
const BufferLimitBytes = 32 << 10

// progressEvery 是进度回调的行间隔。
const progressEvery = 4096

// Stage 是导出流水线上可被观测的环节。
type Stage string

const (
	StageStart     Stage = "start"
	StageQuery     Stage = "query"     // 取数：把结果集读进来
	StageEncode    Stage = "encode"    // 序列化：把行拼成响应字节
	StageTransport Stage = "transport" // 写出：把字节交给客户端/响应
	StageDone      Stage = "done"
)

// Task 是一次导出任务。ResultBytes 是结果集的原始字节量（不含每行换行）。
type Task struct {
	Name     string
	Rows     int
	RowBytes int
}

// ResultBytes 返回结果集原始字节数（未计每行的结构/换行开销）。
func (t Task) ResultBytes() int64 { return int64(t.Rows) * int64(t.RowBytes) }

// MustStream 判定任务是否必须流式：结果集超过一块缓冲就必须流式。
func MustStream(t Task, bufBytes int) bool { return t.ResultBytes() > int64(bufBytes) }

// StreamingStages 返回该任务必须改为流式处理的环节。
// 结果集不超过缓冲时返回空集合（缓冲路径即可）。
// 超限任务的三个环节都不能整批驻留：query 不能一次性收全行、
// encode 不能拼完整响应体、transport 不能整块写。
func StreamingStages(t Task, bufBytes int) []Stage {
	if !MustStream(t, bufBytes) {
		return nil
	}
	return []Stage{StageQuery, StageEncode, StageTransport}
}

// Classify 是单个任务的流式判定结果。
type Classify struct {
	Task        Task
	ResultBytes int64
	MustStream  bool
	Stages      []Stage
}

// ClassifyTasks 对任务清单逐个判定。返回的集合 S 恰好是结果集超过缓冲的任务，
// 因而 |S| 等于“结果集超出缓冲的导出任务数”。
func ClassifyTasks(tasks []Task, bufBytes int) []Classify {
	out := make([]Classify, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, Classify{
			Task:        t,
			ResultBytes: t.ResultBytes(),
			MustStream:  MustStream(t, bufBytes),
			Stages:      StreamingStages(t, bufBytes),
		})
	}
	return out
}

// Sink 接收导出的字节。真实实现可指向 http.ResponseWriter；
// 实验实现可指向 bytes.Buffer 或限速客户端。
type Sink interface {
	Write(p []byte) (int, error)
}

// Reporter 接收环节与进度。实现应尽量廉价；OOM 时最后一条记录用于定位环节。
type Reporter interface {
	Progress(stage Stage, rowsDone int, stageBytes int64)
}

// NopReporter 丢弃一切进度。
type NopReporter struct{}

// Progress 实现 Reporter。
func (NopReporter) Progress(Stage, int, int64) {}

// Stats 是一次导出运行的可核对指标。
type Stats struct {
	Task       Task
	Mode       string
	ChunkBytes int
	SinkCalls  int
	RowsOut    int
	BytesOut   int64

	Duration time.Duration // 从开始取数到最后一个字节交给 Sink

	FetchTime     time.Duration // 取数（生成/读取行）累计
	EncodeTime    time.Duration // 序列化进缓冲累计
	TransportTime time.Duration // 写出到 Sink（含模拟客户端成本）累计
}

// makeRow 分配并填充一行，长度为 b。前缀是行号，其余是按行号变化的内容。
func makeRow(i, b int) []byte {
	row := make([]byte, b)
	fillRow(row, i)
	return row
}

// fillRow 把第 i 行填入 dst，长度不变，无分配。
func fillRow(dst []byte, i int) {
	for j := range dst {
		dst[j] = byte('a' + (i*7+j*13)%26)
	}
	var num [20]byte
	n := len(num)
	x := i
	for {
		n--
		num[n] = byte('0' + x%10)
		x /= 10
		if x == 0 {
			break
		}
	}
	copy(dst, num[n:])
	if len(dst) > len(num[n:]) {
		dst[len(num[n:])] = ','
	}
}

// writeAll 把 p 全部写入 sink，每次底层 Write 计一次调用；
// 遇到错误立即返回。
func writeAll(sink Sink, p []byte, calls *int) error {
	for len(p) > 0 {
		m, err := sink.Write(p)
		*calls++
		if m > 0 {
			p = p[m:]
		}
		if err != nil {
			return err
		}
		if m == 0 {
			return io.ErrNoProgress
		}
	}
	return nil
}

func validate(t Task) error {
	if t.RowBytes < 2 {
		return fmt.Errorf("RowBytes=%d 过小", t.RowBytes)
	}
	if t.Rows < 0 {
		return fmt.Errorf("Rows=%d 不能为负", t.Rows)
	}
	return nil
}

// Buffered 跑缓冲路径：查询全量、序列化全量、整块写出。
// 峰值约为 行切片 + 每行字符串 + 完整响应体（两者同时存活），
// 随 Rows 与 RowBytes 线性增长。
func Buffered(t Task, sink Sink, rep Reporter) (Stats, error) {
	if sink == nil {
		return Stats{}, errors.New("nil sink")
	}
	if rep == nil {
		rep = NopReporter{}
	}
	if err := validate(t); err != nil {
		return Stats{}, err
	}
	st := Stats{Task: t, Mode: "buffered"}
	began := time.Now()

	// 环节一：取数，全部行驻留内存。
	rep.Progress(StageStart, 0, 0)
	rep.Progress(StageQuery, 0, 0)
	qb := time.Now()
	rows := make([][]byte, 0, t.Rows)
	for i := 0; i < t.Rows; i++ {
		rows = append(rows, makeRow(i, t.RowBytes))
		if i%progressEvery == 0 {
			rep.Progress(StageQuery, i, int64(i*t.RowBytes))
		}
	}
	st.FetchTime = time.Since(qb)
	rep.Progress(StageQuery, t.Rows, t.ResultBytes())

	// 环节二：序列化，拼出完整响应体（与 rows 同时存活）。
	eb := time.Now()
	rep.Progress(StageEncode, 0, 0)
	var body bytes.Buffer
	body.Grow(int(t.ResultBytes() + int64(t.Rows)))
	for i, row := range rows {
		body.Write(row)
		body.WriteByte('\n')
		if i%progressEvery == 0 {
			rep.Progress(StageEncode, i, int64(body.Len()))
		}
	}
	st.EncodeTime = time.Since(eb)
	rep.Progress(StageEncode, t.Rows, int64(body.Len()))

	// 环节三：整块写出。
	tb := time.Now()
	rep.Progress(StageTransport, t.Rows, int64(body.Len()))
	p := body.Bytes()
	if err := writeAll(sink, p, &st.SinkCalls); err != nil {
		st.TransportTime = time.Since(tb)
		st.Duration = time.Since(began)
		return st, err
	}
	st.TransportTime = time.Since(tb)
	st.BytesOut = int64(len(p))
	st.RowsOut = t.Rows
	st.Duration = time.Since(began)
	rep.Progress(StageDone, t.Rows, st.BytesOut)
	return st, nil
}

// chunkWriter 把写入的字节攒进固定块缓冲，块满即通过 sink 写出。
// 单个 Write 跨越块边界时会自动拆成多个块，因此块大小可以小于一行。
type chunkWriter struct {
	buf    []byte
	filled int
	sink   Sink
	calls  *int
	bytes  *int64
	tWrite *time.Duration
}

func (c *chunkWriter) Write(p []byte) error {
	for len(p) > 0 {
		if c.filled == len(c.buf) {
			if err := c.flush(); err != nil {
				return err
			}
		}
		n := copy(c.buf[c.filled:], p)
		c.filled += n
		p = p[n:]
		if c.filled == len(c.buf) {
			if err := c.flush(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *chunkWriter) flush() error {
	if c.filled == 0 {
		return nil
	}
	tb := time.Now()
	p := c.buf[:c.filled]
	if err := writeAll(c.sink, p, c.calls); err != nil {
		*c.tWrite += time.Since(tb)
		return err
	}
	*c.tWrite += time.Since(tb)
	*c.bytes += int64(c.filled)
	c.filled = 0
	return nil
}

// Stream 跑流式路径：逐行取数，写入固定大小的块缓冲，块满即写出。
// 峰值约为 块缓冲 + 单行复用缓冲（另加运行时余量），与 Rows 无关。
func Stream(t Task, chunkBytes int, sink Sink, rep Reporter) (Stats, error) {
	if sink == nil {
		return Stats{}, errors.New("nil sink")
	}
	if rep == nil {
		rep = NopReporter{}
	}
	if err := validate(t); err != nil {
		return Stats{}, err
	}
	if chunkBytes <= 0 {
		chunkBytes = BufferLimitBytes
	}
	st := Stats{Task: t, Mode: "stream", ChunkBytes: chunkBytes}
	began := time.Now()

	rowBuf := make([]byte, t.RowBytes) // 单行复用，模拟驱动把一行读进固定缓冲
	cw := &chunkWriter{
		buf:    make([]byte, chunkBytes),
		sink:   sink,
		calls:  &st.SinkCalls,
		bytes:  &st.BytesOut,
		tWrite: &st.TransportTime,
	}

	rep.Progress(StageStart, 0, 0)
	rep.Progress(StageQuery, 0, 0)
	var fetchTotal, encodeTotal time.Duration
	var err error
	for i := 0; i < t.Rows; i++ {
		fb := time.Now()
		fillRow(rowBuf, i) // 取数（游标逐行读取）
		fetchTotal += time.Since(fb)

		eb := time.Now()
		// 序列化进块缓冲；chunkWriter 负责满块刷新与跨行拆分。
		if err = cw.Write(rowBuf); err == nil {
			err = cw.WriteByte('\n')
		}
		encodeTotal += time.Since(eb)
		if err != nil {
			rep.Progress(StageTransport, i, st.BytesOut)
			break
		}
		if i%progressEvery == 0 {
			rep.Progress(StageEncode, i, st.BytesOut)
		}
	}
	if err == nil {
		err = cw.flush()
	}
	st.FetchTime = fetchTotal
	st.EncodeTime = encodeTotal
	st.RowsOut = t.Rows
	st.Duration = time.Since(began)
	if err != nil {
		return st, err
	}
	rep.Progress(StageDone, t.Rows, st.BytesOut)
	return st, nil
}

// WriteByte 便于逐行追加换行。
func (c *chunkWriter) WriteByte(b byte) error {
	return c.Write([]byte{b})
}
