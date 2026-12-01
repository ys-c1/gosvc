package bodylimit

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// 日志口径（Mode）：
//
//	slice_parse —— 题面模型：网关按 L 切片，把切片交给 JSON 解析器，逐请求记录截断与解析结果；
//	edge_reject —— 生产常见边缘口径：网关按 Content-Length/上限直接 413 拒绝，不调用解析器。
const (
	ModeSliceParse = "slice_parse"
	ModeEdgeReject = "edge_reject"
)

// Record 是网关日志的一行（一个请求一条；JSONL）。
type Record struct {
	TSUTC        string  `json:"ts_utc"`
	Mode         string  `json:"mode"`
	Group        string  `json:"group"`
	ReqID        string  `json:"req_id"`
	LimitBytes   int64   `json:"limit_bytes"`
	MsgBytes     int64   `json:"msg_bytes"`
	SeenBytes    int64   `json:"seen_bytes"`
	Cut          bool    `json:"cut"`
	CutBytes     int64   `json:"cut_bytes"`
	Truncated    bool    `json:"truncated"`
	ParseInvoked bool    `json:"parse_invoked"`
	ParseOK      bool    `json:"parse_ok"`
	ParseErr     string  `json:"parse_err,omitempty"`
	HTTPStatus   int     `json:"http_status"`
	SliceReadMS  float64 `json:"slice_read_ms"`
	ClientStatus int     `json:"client_status,omitempty"`
	ClientErr    string  `json:"client_err,omitempty"`
	ClientMS     float64 `json:"client_ms,omitempty"`
	Transport    string  `json:"transport"`
}

// ClientRecord 是客户端侧独立观测，用于与网关日志按 ReqID 逐条 join。
type ClientRecord struct {
	TSUTC     string  `json:"ts_utc"`
	Mode      string  `json:"mode"`
	Group     string  `json:"group"`
	ReqID     string  `json:"req_id"`
	MsgBytes  int64   `json:"msg_bytes"`
	Status    int     `json:"status"`
	Err       string  `json:"err,omitempty"`
	LatencyMS float64 `json:"latency_ms"`
}

// JSONLLogger 串行化写 JSONL（网关处理器与工作负载可能并发无关，但保持日志器通用）。
type JSONLLogger struct {
	mu   sync.Mutex
	f    *os.File
	enc  *json.Encoder
	path string
}

func NewJSONLLogger(path string) (*JSONLLogger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.Create(path) // 每次实验重写，保证产物对应本轮运行
	if err != nil {
		return nil, err
	}
	return &JSONLLogger{f: f, enc: json.NewEncoder(f), path: path}, nil
}

func (l *JSONLLogger) Write(v any) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.enc.Encode(v)
}

func (l *JSONLLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// ReadRecords 回读网关 JSONL 日志（对账程序走磁盘，不使用内存中的记录）。
func ReadRecords(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var recs []Record
	dec := json.NewDecoder(f)
	for dec.More() {
		var r Record
		if err := dec.Decode(&r); err != nil {
			return nil, err
		}
		recs = append(recs, r)
	}
	return recs, nil
}

// ReadClientRecords 回读客户端观测 JSONL。
func ReadClientRecords(path string) ([]ClientRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var recs []ClientRecord
	dec := json.NewDecoder(f)
	for dec.More() {
		var r ClientRecord
		if err := dec.Decode(&r); err != nil {
			return nil, err
		}
		recs = append(recs, r)
	}
	return recs, nil
}

// WriteRecordsCSV 把网关记录写成扁平 CSV，方便表格工具逐条核对。
func WriteRecordsCSV(path string, recs []Record) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := []string{
		"ts_utc", "mode", "group", "req_id", "limit_bytes", "msg_bytes", "seen_bytes",
		"cut", "cut_bytes", "truncated", "parse_invoked", "parse_ok", "parse_err",
		"http_status", "slice_read_ms", "client_status", "client_err", "client_ms", "transport",
	}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, r := range recs {
		row := []string{
			r.TSUTC, r.Mode, r.Group, r.ReqID,
			strconv.FormatInt(r.LimitBytes, 10), strconv.FormatInt(r.MsgBytes, 10),
			strconv.FormatInt(r.SeenBytes, 10), strconv.FormatBool(r.Cut),
			strconv.FormatInt(r.CutBytes, 10), strconv.FormatBool(r.Truncated),
			strconv.FormatBool(r.ParseInvoked), strconv.FormatBool(r.ParseOK), r.ParseErr,
			strconv.Itoa(r.HTTPStatus), strconv.FormatFloat(r.SliceReadMS, 'f', 3, 64),
			strconv.Itoa(r.ClientStatus), r.ClientErr,
			strconv.FormatFloat(r.ClientMS, 'f', 3, 64), r.Transport,
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}
