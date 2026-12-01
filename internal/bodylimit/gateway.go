package bodylimit

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// GatewayResult 是一次真实网关实验的产物位置与运行参数。
type GatewayResult struct {
	Addr             string `json:"addr"`
	Dir              string `json:"dir"`
	GatewayLogPath   string `json:"gateway_log_path"`
	ClientLogPath    string `json:"client_log_path"`
	RequestsPerGroup int    `json:"requests_per_group"`
	TotalRequests    int    `json:"total_requests"`
}

// RunGateway 在 127.0.0.1 随机端口起真实 net/http 网关，对四组网格各发 perGroup 条
// 精确长度的合法 JSON 报文，覆盖两种口径：
//
//	/s/<G>  slice_parse：按 L 切片后解析（题面模型，主核对对象）；
//	/e/<G>  edge_reject ：按 Content-Length 超 L 直接 413（生产边缘常见口径，对照）。
//
// 网关逐请求把记录流式写入 gateway-records.jsonl；客户端把独立观测写入 client-records.jsonl。
// 请求串行发送、连接不复用（DisableKeepAlives），保证日志顺序与台账可逐条追溯。
func RunGateway(dir string, perGroup int) (*GatewayResult, error) {
	if perGroup <= 0 {
		perGroup = 10
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	gwLog, err := NewJSONLLogger(filepath.Join(dir, "gateway-records.jsonl"))
	if err != nil {
		return nil, err
	}
	clLog, err := NewJSONLLogger(filepath.Join(dir, "client-records.jsonl"))
	if err != nil {
		gwLog.Close()
		return nil, err
	}

	groups := DefaultGroups()
	byID := map[string]Group{}
	for _, g := range groups {
		byID[g.ID] = g
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/s/", func(w http.ResponseWriter, r *http.Request) {
		g, ok := byID[strings.TrimPrefix(r.URL.Path, "/s/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		handleSliceParse(w, r, g, gwLog)
	})
	mux.HandleFunc("/e/", func(w http.ResponseWriter, r *http.Request) {
		g, ok := byID[strings.TrimPrefix(r.URL.Path, "/e/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		handleEdgeReject(w, r, g, gwLog)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		gwLog.Close()
		clLog.Close()
		return nil, err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	addr := ln.Addr().String()

	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			MaxIdleConns:      0,
			IdleConnTimeout:   time.Second,
		},
	}

	ctx := context.Background()
	total := 0
	seq := 0
	for _, mode := range []string{ModeSliceParse, ModeEdgeReject} {
		prefix := "/s/"
		tag := "SP"
		if mode == ModeEdgeReject {
			prefix = "/e/"
			tag = "ER"
		}
		for _, g := range groups {
			for i := 1; i <= perGroup; i++ {
				seq++
				reqID := fmt.Sprintf("%s-%s-%03d", tag, g.ID, i)
				body := SampleBody(seq, g.MsgBytes) // 每条报文长度都恰好等于本组 M
				req, err := http.NewRequestWithContext(ctx, http.MethodPost,
					"http://"+addr+prefix+g.ID, bytes.NewReader(body))
				if err != nil {
					return nil, err
				}
				req.Header.Set("X-Req-ID", reqID)
				req.Header.Set("X-Group", g.ID)
				req.Header.Set("Content-Type", "application/json")

				t0 := time.Now()
				resp, doErr := client.Do(req)
				latMS := float64(time.Since(t0).Microseconds()) / 1000.0
				cr := ClientRecord{
					TSUTC: nowUTC(), Mode: mode, Group: g.ID, ReqID: reqID,
					MsgBytes: g.MsgBytes, LatencyMS: latMS,
				}
				if doErr != nil {
					cr.Err = doErr.Error()
				} else {
					cr.Status = resp.StatusCode
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				_ = clLog.Write(cr)
				total++
			}
		}
	}

	// 给日志写入留一个确定的落盘顺序点（串行请求，写入在处理器内同步完成）。
	if err := srv.Close(); err != nil {
		return nil, err
	}
	select {
	case err := <-serveErr:
		if err != nil && err != http.ErrServerClosed {
			return nil, err
		}
	default:
	}
	if err := gwLog.Close(); err != nil {
		return nil, err
	}
	if err := clLog.Close(); err != nil {
		return nil, err
	}

	return &GatewayResult{
		Addr:             addr,
		Dir:              dir,
		GatewayLogPath:   filepath.Join(dir, "gateway-records.jsonl"),
		ClientLogPath:    filepath.Join(dir, "client-records.jsonl"),
		RequestsPerGroup: perGroup,
		TotalRequests:    total,
	}, nil
}

// handleSliceParse 实现题面模型：读至多 L+1 字节 → 溢出则切前 L → 解析切片 → 记录。
func handleSliceParse(w http.ResponseWriter, r *http.Request, g Group, log *JSONLLogger) {
	t0 := time.Now()
	// LimitReader 读 L+1：若能读到 L+1，说明完整报文至少 L+1 字节，必然 M>L。
	raw, _ := io.ReadAll(io.LimitReader(r.Body, g.LimitBytes+1))
	readMS := float64(time.Since(t0).Microseconds()) / 1000.0

	cut := int64(len(raw)) > g.LimitBytes
	var sliced []byte
	if cut {
		sliced = raw[:g.LimitBytes]
	} else {
		sliced = raw
	}
	pr := ParseBody(sliced)

	// 截断后排空剩余请求体（计数实验不限速，回环上为微秒级），
	// 使客户端能干净收到响应；切片与解析的语义不受影响。
	if cut {
		_, _ = io.Copy(io.Discard, r.Body)
	}

	status := http.StatusOK
	switch {
	case cut:
		status = http.StatusRequestEntityTooLarge // 413：上限切片已切断
	case !pr.ParseOK:
		status = http.StatusBadRequest // 未切断却解析失败（本实验的合法报文不会出现）
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"group":%q,"mode":"slice_parse","truncated":%v,"parse_ok":%v}`,
		g.ID, cut, pr.ParseOK)

	msgBytes := r.ContentLength
	if msgBytes < 0 {
		msgBytes = int64(len(raw)) // 兜底（本实验客户端必带 Content-Length）
	}
	rec := Record{
		TSUTC: nowUTC(), Mode: ModeSliceParse, Group: g.ID,
		ReqID:      r.Header.Get("X-Req-ID"),
		LimitBytes: g.LimitBytes, MsgBytes: msgBytes,
		SeenBytes: int64(len(sliced)), Cut: cut,
		CutBytes:  maxInt64(0, msgBytes-g.LimitBytes),
		Truncated: cut, ParseInvoked: true, ParseOK: pr.ParseOK, ParseErr: pr.ParseErr,
		HTTPStatus: status, SliceReadMS: readMS, Transport: "loopback-http",
	}
	_ = log.Write(rec)
}

// handleEdgeReject 模拟生产边缘网关（nginx client_max_body_size /  ingress）：
// 仅凭 Content-Length 超上限即 413，不做切片、不调用业务解析器。
func handleEdgeReject(w http.ResponseWriter, r *http.Request, g Group, log *JSONLLogger) {
	t0 := time.Now()
	over := r.ContentLength > g.LimitBytes
	if over {
		_, _ = io.Copy(io.Discard, r.Body) // 排空以干净回响应
		readMS := float64(time.Since(t0).Microseconds()) / 1000.0
		status := http.StatusRequestEntityTooLarge
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"group":%q,"mode":"edge_reject","rejected":true}`, g.ID)
		rec := Record{
			TSUTC: nowUTC(), Mode: ModeEdgeReject, Group: g.ID,
			ReqID:      r.Header.Get("X-Req-ID"),
			LimitBytes: g.LimitBytes, MsgBytes: r.ContentLength,
			SeenBytes: 0, Cut: true, CutBytes: r.ContentLength - g.LimitBytes,
			Truncated: true, ParseInvoked: false,
			HTTPStatus: status, SliceReadMS: readMS, Transport: "loopback-http",
		}
		_ = log.Write(rec)
		return
	}

	raw, _ := io.ReadAll(r.Body)
	pr := ParseBody(raw)
	readMS := float64(time.Since(t0).Microseconds()) / 1000.0
	status := http.StatusOK
	if !pr.ParseOK {
		status = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"group":%q,"mode":"edge_reject","rejected":false,"parse_ok":%v}`, g.ID, pr.ParseOK)
	rec := Record{
		TSUTC: nowUTC(), Mode: ModeEdgeReject, Group: g.ID,
		ReqID:      r.Header.Get("X-Req-ID"),
		LimitBytes: g.LimitBytes, MsgBytes: r.ContentLength,
		SeenBytes: int64(len(raw)), Cut: false, Truncated: false,
		ParseInvoked: true, ParseOK: pr.ParseOK, ParseErr: pr.ParseErr,
		HTTPStatus: status, SliceReadMS: readMS, Transport: "loopback-http",
	}
	_ = log.Write(rec)
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// ArtifactPaths 汇总产物路径，便于 main 与测试使用。
type ArtifactPaths struct {
	Dir           string
	GatewayJSONL  string
	ClientJSONL   string
	GatewayCSV    string
	GroupsCSV     string
	ReconcileJSON string
	ReconcileMD   string
	OccupancyJSON string
	IntervalJSON  string
	LabText       string
}

func Paths(dir string) ArtifactPaths {
	return ArtifactPaths{
		Dir:           dir,
		GatewayJSONL:  filepath.Join(dir, "gateway-records.jsonl"),
		ClientJSONL:   filepath.Join(dir, "client-records.jsonl"),
		GatewayCSV:    filepath.Join(dir, "gateway-records.csv"),
		GroupsCSV:     filepath.Join(dir, "groups.csv"),
		ReconcileJSON: filepath.Join(dir, "reconciliation.json"),
		ReconcileMD:   filepath.Join(dir, "reconciliation.md"),
		OccupancyJSON: filepath.Join(dir, "occupancy.json"),
		IntervalJSON:  filepath.Join(dir, "interval-scan.json"),
		LabText:       filepath.Join(dir, "bodylab.txt"),
	}
}
