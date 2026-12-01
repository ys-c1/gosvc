package api

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gosvc/internal/health"
)

func probeApp(t *testing.T, checks map[string]health.Check, timeoutMS int) *App {
	t.Helper()
	opt := DefaultOptions()
	opt.ReadyChecks = checks
	opt.ReadyTimeoutMS = timeoutMS
	a, err := New(opt)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestLivezAlwaysAlive 复现题面第一段：依赖（数据库）断开时，
// 存活探针打到本进程仍返回 200——它只证明进程活着。
func TestLivezAlwaysAlive(t *testing.T) {
	a := probeApp(t, map[string]health.Check{
		"db": func() error { return errors.New("dial tcp 10.0.0.5:5432: connect: connection refused") },
	}, 2000)
	// 不带任何租户令牌：探针不经过鉴权链。
	r := a.Serve(&Req{Method: "GET", Path: "/livez"})
	if r.Code != 200 {
		t.Fatalf("db 断开时 /livez 必须仍 200（liveness 不查依赖），实为 %d body=%s", r.Code, r.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(r.Body, &body); err != nil || body["status"] != "alive" {
		t.Fatalf("/livez 响应异常：%s err=%v", r.Body, err)
	}
}

// TestReadyzReflectsDependencies 就绪探针必须跑依赖检查：db 断 → 503 且带明细。
func TestReadyzReflectsDependencies(t *testing.T) {
	a := probeApp(t, map[string]health.Check{
		"db":    func() error { return errors.New("connection refused") },
		"cache": func() error { return nil },
	}, 2000)
	r := a.Serve(&Req{Method: "GET", Path: "/readyz"})
	if r.Code != 503 {
		t.Fatalf("db 失败时 /readyz 应为 503，实为 %d", r.Code)
	}
	var body struct {
		Ready  bool              `json:"ready"`
		Checks map[string]string `json:"checks"`
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatalf("响应不是合法 JSON：%v body=%s", err, r.Body)
	}
	if body.Ready || body.Checks["db"] != "connection refused" || body.Checks["cache"] != "ok" {
		t.Fatalf("就绪明细不符：%+v", body)
	}
}

// TestReadyzOKWhenDepsHealthy 依赖全过 → 200。
func TestReadyzOKWhenDepsHealthy(t *testing.T) {
	a := newApp(t) // DefaultOptions 自带恒 ok 的 db 占位
	r := a.Serve(&Req{Method: "GET", Path: "/readyz"})
	if r.Code != 200 {
		t.Fatalf("依赖健康时 /readyz 应为 200，实为 %d body=%s", r.Code, r.Body)
	}
	if !strings.Contains(string(r.Body), `"ready":true`) {
		t.Fatalf("响应应声明 ready=true：%s", r.Body)
	}
}

// TestReadyzTimeout 慢依赖超过超时 → 503 且该项记 timeout。
func TestReadyzTimeout(t *testing.T) {
	a := probeApp(t, map[string]health.Check{
		"db": func() error { time.Sleep(400 * time.Millisecond); return nil },
	}, 50)
	start := time.Now()
	r := a.Serve(&Req{Method: "GET", Path: "/readyz"})
	elapsed := time.Since(start)
	if r.Code != 503 {
		t.Fatalf("超时检查应使 /readyz=503，实为 %d", r.Code)
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("超时应在 ~50ms 级返回，实际 %v", elapsed)
	}
	if !strings.Contains(string(r.Body), `"db":"timeout"`) {
		t.Fatalf("超时明细缺失：%s", r.Body)
	}
}

// TestProbePathsBypassAuthAndMethod 探针路径不要求令牌；错误方法不落探针。
func TestProbePathsBypassAuthAndMethod(t *testing.T) {
	a := newApp(t)
	for _, p := range []string{"/livez", "/readyz"} {
		if r := a.Serve(&Req{Method: "GET", Path: p}); r.Code != 200 {
			t.Fatalf("%s 无令牌应可访问且默认依赖健康，code=%d body=%s", p, r.Code, r.Body)
		}
	}
	if r := a.Serve(&Req{Method: "POST", Path: "/livez"}); r.Code != 404 {
		t.Fatalf("POST /livez 无此路由应 404，实为 %d", r.Code)
	}
	// 探针请求不应被限流中间件影响：连续 200 次 /livez 全部 200。
	for i := 0; i < 200; i++ {
		if r := a.Serve(&Req{Method: "GET", Path: "/livez"}); r.Code != 200 {
			t.Fatalf("第 %d 次 /livez code=%d（探针不应走租户限流）", i, r.Code)
		}
	}
}
