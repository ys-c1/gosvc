package httpsrv_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"gosvc/api"
	"gosvc/internal/deps"
	"gosvc/internal/health"
	"gosvc/internal/httpsrv"
)

// startTestServer 起一个真实监听的桥接服务器，返回 baseURL 与清理函数。
func startTestServer(t *testing.T, app *api.App) (string, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httpsrv.New(app, lis.Addr().String())
	go func() { _ = srv.Serve(lis) }()
	base := "http://" + lis.Addr().String()
	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = lis.Close()
	}
	return base, cleanup
}

func getReadyz(t *testing.T, base string) (int, string, map[string]any) {
	t.Helper()
	resp, err := http.Get(base + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var payload map[string]any
	_ = json.Unmarshal(body, &payload)
	return resp.StatusCode, resp.Header.Get("X-Ready-State"), payload
}

func TestRealHTTPReadyzContract(t *testing.T) {
	opt := api.DefaultOptions()
	opt.RatePerSec = 10000
	app, err := api.New(opt)
	if err != nil {
		t.Fatal(err)
	}
	tr := health.NewTracker()
	app.Router.Add("GET", "/readyz", api.ReadyHandler(tr))
	app.Router.Add("GET", "/healthz", api.HealthzHandler())

	base, cleanup := startTestServer(t, app)
	defer cleanup()

	// 不启动检查器：状态确定性地停在 unknown。
	code, hdr, payload := getReadyz(t, base)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("Unknown 经真实 HTTP 应 503，实为 %d", code)
	}
	if hdr != "unknown" || payload["state"] != "unknown" {
		t.Fatalf("应自证 unknown：header=%q body=%v", hdr, payload)
	}

	// 启动 200ms 超时检查器，三项短延迟依赖，应很快 Ready。
	fleet := deps.NewFleet(120*time.Millisecond, 70*time.Millisecond, 30*time.Millisecond)
	checker := health.NewChecker(fleet.Checks(), 200*time.Millisecond, tr, health.WithInterval(5*time.Millisecond))
	if !checker.RunUntilReady(context.Background(), 2*time.Second) {
		t.Fatal("检查器未在 2s 内 Ready")
	}
	code, hdr, payload = getReadyz(t, base)
	if code != http.StatusOK || hdr != "ready" || payload["state"] != "ready" {
		t.Fatalf("Ready 应 200/ready：code=%d hdr=%q body=%v", code, hdr, payload)
	}

	// liveness 不带任何依赖判断。
	resp, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz 应 200，实为 %d", resp.StatusCode)
	}
}

func TestRealHTTPAdmittedBeforeDBReadyReturns503(t *testing.T) {
	opt := api.DefaultOptions()
	opt.RatePerSec = 10000
	app, err := api.New(opt)
	if err != nil {
		t.Fatal(err)
	}
	// db 150ms 才连上；测试在构造后立刻发请求，必然落在未连接窗口。
	fleet := deps.NewFleet(150*time.Millisecond, 80*time.Millisecond, 30*time.Millisecond)
	httpsrv.RegisterOrderRoute(app, fleet)
	base, cleanup := startTestServer(t, app)
	defer cleanup()

	post := func() (int, map[string]string) {
		req, _ := http.NewRequest(http.MethodPost, base+"/orders/42/pay", nil)
		req.Header.Set("X-Token", "t-demo")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		var p map[string]string
		_ = json.Unmarshal(body, &p)
		return resp.StatusCode, p
	}

	// 启动瞬间放流 -> 503 且点名 db（还没连上数据库）。
	code, p := post()
	if code != http.StatusServiceUnavailable {
		t.Fatalf("依赖未连时应 503，实为 %d", code)
	}
	if p["dependency"] != "db" {
		t.Fatalf("应点名 db 未就绪，实为 %v", p)
	}

	// 等三项全连后同样请求 -> 200。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !fleet.AllConnected() {
		time.Sleep(5 * time.Millisecond)
	}
	if !fleet.AllConnected() {
		t.Fatal("依赖未在预期时间内连上")
	}
	code, p = post()
	if code != http.StatusOK {
		t.Fatalf("依赖全连后应 200，实为 %d body=%v", code, p)
	}
}
