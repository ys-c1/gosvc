package httpsrv

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gosvc/api"
	"gosvc/internal/health"
)

// TestHTTPProbesSplit 用真实 HTTP 栈验证：db 断开时
// GET /livez 仍 200（进程活着），GET /readyz 返回 503（依赖不可用）。
func TestHTTPProbesSplit(t *testing.T) {
	dbDown := false
	opt := api.DefaultOptions()
	opt.ReadyTimeoutMS = 500
	opt.ReadyChecks = map[string]health.Check{
		"db": func() error {
			if dbDown {
				return errors.New("connection refused")
			}
			return nil
		},
	}
	app, err := api.New(opt)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(app))
	defer srv.Close()
	client := &http.Client{Timeout: 3 * time.Second}

	get := func(path string) (int, string) {
		resp, err := client.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// 依赖正常：两个探针都 200。
	if code, body := get("/livez"); code != 200 || !strings.Contains(body, `"alive"`) {
		t.Fatalf("健康时 /livez=%d %s", code, body)
	}
	if code, body := get("/readyz"); code != 200 || !strings.Contains(body, `"ready":true`) {
		t.Fatalf("健康时 /readyz=%d %s", code, body)
	}

	// 模拟数据库断开：存活探针依旧 200，就绪探针 503 且点名 db。
	dbDown = true
	if code, body := get("/livez"); code != 200 {
		t.Fatalf("db 断开后 /livez 必须仍 200，实为 %d body=%s", code, body)
	}
	code, body := get("/readyz")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("db 断开后 /readyz 应 503，实为 %d body=%s", code, body)
	}
	if !strings.Contains(body, `"ready":false`) || !strings.Contains(body, `"db":"connection refused"`) {
		t.Fatalf("/readyz 应带 db 失败明细：%s", body)
	}

	// 恢复后就绪回到 200（模拟依赖恢复 + 探针下一轮）。
	dbDown = false
	if code, _ := get("/readyz"); code != 200 {
		t.Fatalf("依赖恢复后 /readyz 应回到 200，实为 %d", code)
	}
}
