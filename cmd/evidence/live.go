package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"gosvc/api"
	"gosvc/internal/deps"
	"gosvc/internal/health"
	"gosvc/internal/httpsrv"
)

// 真实实测使用的三项依赖连接延迟（毫秒）。
const (
	liveDBMS     = 160
	liveCacheMS  = 90
	liveMQMS     = 40
	liveRequests = 120
	livePacing   = 4 * time.Millisecond
)

// traceSample 是 Tracker 状态的一次轮询采样。
type traceSample struct {
	TMS   int64  `json:"t_ms"`
	State string `json:"state"`
	Round int    `json:"round"`
}

// roundTrace 是一轮检查的采集记录。
type roundTrace struct {
	Round      int               `json:"round"`
	AtMS       int64             `json:"at_ms"`
	DurationMS float64           `json:"duration_ms"`
	State      string            `json:"state"`
	Checks     map[string]string `json:"checks"`
}

// healthTraceFile 是单次超时配置下的真实状态轨迹。
type healthTraceFile struct {
	TimeoutMS       int           `json:"timeout_ms"`
	DepProfile      string        `json:"dep_profile"`
	InitialState    string        `json:"initial_state"`
	UnknownObserved bool          `json:"unknown_observed"`
	ReachedReady    bool          `json:"reached_ready"`
	ReadyAtMS       int64         `json:"ready_at_ms"`
	Samples         []traceSample `json:"samples"`
	Rounds          []roundTrace  `json:"rounds"`
}

func runHealthTrace(timeout time.Duration) *healthTraceFile {
	fleet := deps.NewFleet(liveDBMS*time.Millisecond, liveCacheMS*time.Millisecond, liveMQMS*time.Millisecond)
	tr := health.NewTracker()
	trace := &healthTraceFile{
		TimeoutMS:    int(timeout / time.Millisecond),
		DepProfile:   fmt.Sprintf("db=%dms cache=%dms mq=%dms", liveDBMS, liveCacheMS, liveMQMS),
		InitialState: string(tr.State()),
		Samples:      []traceSample{},
		Rounds:       []roundTrace{},
	}
	start := time.Now()
	var mu sync.Mutex
	checker := health.NewChecker(fleet.Checks(), timeout, tr,
		health.WithInterval(10*time.Millisecond),
		health.WithOnRound(func(r health.RoundReport) {
			mu.Lock()
			defer mu.Unlock()
			trace.Rounds = append(trace.Rounds, roundTrace{
				Round:      r.Round,
				AtMS:       time.Since(start).Milliseconds(),
				DurationMS: float64(r.Duration.Microseconds()) / 1000.0,
				State:      string(r.State),
				Checks:     r.Checks,
			})
		}),
	)

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	checkerDone := make(chan struct{})
	go func() {
		checker.Start(ctx)
		close(checkerDone)
	}()

	deadline := time.Now().Add(1300 * time.Millisecond)
	for time.Now().Before(deadline) {
		st := tr.State()
		trace.Samples = append(trace.Samples, traceSample{
			TMS:   time.Since(start).Milliseconds(),
			State: string(st),
			Round: tr.Round(),
		})
		if st == health.StateReady {
			trace.ReachedReady = true
			trace.ReadyAtMS = time.Since(start).Milliseconds()
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	// 停止检查器并等待其退出（含在途一轮与回调），之后再读取 trace.Rounds。
	cancel()
	<-checkerDone
	for _, s := range trace.Samples {
		if s.State == string(health.StateUnknown) {
			trace.UnknownObserved = true
			break
		}
	}
	return trace
}

func firstRoundState(t *healthTraceFile) string {
	if len(t.Rounds) == 0 {
		return "none"
	}
	return t.Rounds[0].State
}

func traceHasTimeout(t *healthTraceFile) bool {
	for _, r := range t.Rounds {
		for _, v := range r.Checks {
			if v == "timeout" {
				return true
			}
		}
	}
	return false
}

func roundCheckSummary(t *healthTraceFile) string {
	parts := []string{}
	for _, r := range t.Rounds {
		parts = append(parts, fmt.Sprintf("R%d@%dms state=%s checks=%v", r.Round, r.AtMS, r.State, r.Checks))
	}
	return join(parts, " | ")
}

// ---- 真实 HTTP 滚动放流对照 ----

type readyzSample struct {
	TMS        int64  `json:"t_ms"`
	HTTPStatus int    `json:"http_status"`
	State      string `json:"x_ready_state"`
}

type httpRequestRecord struct {
	I          int    `json:"i"`
	TMS        int64  `json:"t_ms"`
	Code       int    `json:"code"`
	Dependency string `json:"dependency,omitempty"`
}

type httpRunSummary struct {
	Mode         string              `json:"mode"`
	Policy       string              `json:"policy"`
	BaseURL      string              `json:"base_url"`
	TimeoutMS    int                 `json:"check_timeout_ms"`
	DepProfile   string              `json:"dep_profile"`
	ReadyWaitMS  int64               `json:"ready_wait_ms,omitempty"`
	Requests     int                 `json:"requests"`
	StatusCounts map[int]int         `json:"status_counts"`
	Failed503    int                 `json:"failed_503"`
	Succeeded200 int                 `json:"succeeded_200"`
	ErrorRatePct float64             `json:"error_rate_pct"`
	Records      []httpRequestRecord `json:"records"`
	ReadyzTrace  []readyzSample      `json:"readyz_trace,omitempty"`
}

type httpLiveFile struct {
	Optimistic *httpRunSummary `json:"optimistic_unknown_as_ready"`
	Correct    *httpRunSummary `json:"correct_three_state"`
	Note       string          `json:"note"`
}

type liveStack struct {
	baseURL   string
	fleet     *deps.Fleet
	tracker   *health.Tracker
	server    *httpsrv.Server
	listener  net.Listener
	cancel    context.CancelFunc
	startedAt time.Time
}

func startLiveStack(timeout time.Duration) (*liveStack, error) {
	fleet := deps.NewFleet(liveDBMS*time.Millisecond, liveCacheMS*time.Millisecond, liveMQMS*time.Millisecond)
	startedAt := time.Now()
	opt := api.DefaultOptions()
	opt.RatePerSec = 10000 // 实测流量不受默认 10rps 限流干扰
	app, err := api.New(opt)
	if err != nil {
		return nil, err
	}
	tr := health.NewTracker()
	app.Router.Add("GET", "/readyz", api.ReadyHandler(tr))
	app.Router.Add("GET", "/healthz", api.HealthzHandler())
	httpsrv.RegisterOrderRoute(app, fleet)

	ctx, cancel := context.WithCancel(context.Background())
	checker := health.NewChecker(fleet.Checks(), timeout, tr, health.WithInterval(10*time.Millisecond))
	go checker.Start(ctx)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		cancel()
		return nil, err
	}
	srv := httpsrv.New(app, lis.Addr().String())
	go func() { _ = srv.Serve(lis) }()
	return &liveStack{
		baseURL:   "http://" + lis.Addr().String(),
		fleet:     fleet,
		tracker:   tr,
		server:    srv,
		listener:  lis,
		cancel:    cancel,
		startedAt: startedAt,
	}, nil
}

func (s *liveStack) shutdown() {
	s.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	_ = s.server.Shutdown(ctx)
	_ = s.listener.Close()
}

func runHTTPLiveProof() *httpLiveFile {
	// A) 错误映射 A：导演层把 Unknown 当就绪——不等 /readyz，t0 起按固定节奏放流。
	optStack, err := startLiveStack(200 * time.Millisecond)
	if err != nil {
		fatal("启动乐观实测实例失败: %v", err)
	}
	optSummary := driveTraffic(optStack, "optimistic_immediate", "unknown_as_ready", false)
	optStack.shutdown()

	// B) 正确三段：先轮询 /readyz 到 200/ready，再放同样流量。
	corStack, err := startLiveStack(200 * time.Millisecond)
	if err != nil {
		fatal("启动正确实测实例失败: %v", err)
	}
	corSummary := driveTraffic(corStack, "correct_wait_ready", "three_state", true)
	corStack.shutdown()

	return &httpLiveFile{
		Optimistic: optSummary,
		Correct:    corSummary,
		Note:       "同一依赖剖面 db=160/cache=90/mq=40ms、同一 120 请求 ×4ms 节奏；乐观组 t0 即放流，正确组等 /readyz=ready 后放流。",
	}
}

func driveTraffic(st *liveStack, mode, policy string, waitReady bool) *httpRunSummary {
	client := &http.Client{Timeout: 2 * time.Second}
	sum := &httpRunSummary{
		Mode:         mode,
		Policy:       policy,
		BaseURL:      st.baseURL,
		TimeoutMS:    200,
		DepProfile:   fmt.Sprintf("db=%dms cache=%dms mq=%dms", liveDBMS, liveCacheMS, liveMQMS),
		StatusCounts: map[int]int{},
		Records:      []httpRequestRecord{},
		ReadyzTrace:  []readyzSample{},
	}

	// 并发轮询 /readyz，记录真实状态轨迹（乐观组尤其能看到 unknown->ready）。
	pollStop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(3 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-pollStop:
				return
			case <-ticker.C:
				rec := pollReadyz(client, st.baseURL, st.startedAt)
				if rec != nil {
					sum.ReadyzTrace = append(sum.ReadyzTrace, *rec)
				}
			}
		}
	}()

	if waitReady {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			rec := pollReadyz(client, st.baseURL, st.startedAt)
			if rec != nil && rec.HTTPStatus == http.StatusOK && rec.State == "ready" {
				sum.ReadyWaitMS = rec.TMS
				break
			}
			time.Sleep(3 * time.Millisecond)
		}
	}

	t0 := st.startedAt
	for i := 0; i < liveRequests; i++ {
		rec := httpRequestRecord{I: i, TMS: time.Since(t0).Milliseconds()}
		req, _ := http.NewRequest(http.MethodPost, st.baseURL+"/orders/42/pay", nil)
		req.Header.Set("X-Token", "t-demo")
		resp, err := client.Do(req)
		if err != nil {
			rec.Code = 0
			sum.StatusCounts[0]++
			sum.Records = append(sum.Records, rec)
			time.Sleep(livePacing)
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		rec.Code = resp.StatusCode
		sum.StatusCounts[resp.StatusCode]++
		if resp.StatusCode == http.StatusServiceUnavailable {
			sum.Failed503++
			var payload struct {
				Dependency string `json:"dependency"`
			}
			if json.Unmarshal(body, &payload) == nil {
				rec.Dependency = payload.Dependency
			}
		}
		if resp.StatusCode == http.StatusOK {
			sum.Succeeded200++
		}
		sum.Records = append(sum.Records, rec)
		time.Sleep(livePacing)
	}
	close(pollStop)
	wg.Wait()

	sum.Requests = len(sum.Records)
	if sum.Requests > 0 {
		sum.ErrorRatePct = float64(sum.Failed503) / float64(sum.Requests) * 100
	}
	return sum
}

func pollReadyz(client *http.Client, base string, t0 time.Time) *readyzSample {
	req, _ := http.NewRequest(http.MethodGet, base+"/readyz", nil)
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	return &readyzSample{
		TMS:        time.Since(t0).Milliseconds(),
		HTTPStatus: resp.StatusCode,
		State:      resp.Header.Get("X-Ready-State"),
	}
}
