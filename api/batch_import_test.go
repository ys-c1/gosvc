package api

import (
	"encoding/json"
	"testing"

	"gosvc/internal/batch"
)

// TestBatchImportMappingThroughApp 验证批量导入契约经真实 App 中间件链
// （Recover/RequestID/TenantAuth/RateLimit）写出的码值与结构。
func TestBatchImportMappingThroughApp(t *testing.T) {
	cases := []struct {
		name      string
		ok, failed int
		wantCode  int
		wantOut   string
	}{
		{"全部成功", 100, 0, 200, "succeeded"},
		{"半数部分成功", 50, 50, 207, "partial"},
		{"多数部分成功", 87, 13, 207, "partial"},
		{"少数部分成功", 12, 88, 207, "partial"},
		{"全部失败", 0, 100, 422, "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, err := New(DefaultOptions())
			if err != nil {
				t.Fatal(err)
			}
			a.Router.Add("POST", "/v1/imports", func(c *Ctx) {
				items := make([]batch.ItemResult, 0, tc.ok+tc.failed)
				for i := 0; i < tc.ok; i++ {
					items = append(items, batch.ItemResult{Index: i + 1, RecordKey: "R-ok", Status: "ok"})
				}
				for i := 0; i < tc.failed; i++ {
					items = append(items, batch.ItemResult{
						Index: tc.ok + i + 1, RecordKey: "R-bad", Status: "failed",
						Code: "E_FIELD", Message: "字段非法", Retryable: false,
					})
				}
				r, _ := batch.NewResult("B-T", items)
				batch.Respond(c, r)
			})

			resp := a.Serve(&Req{Method: "POST", Path: "/v1/imports", Token: "t-demo"})
			if resp.Code != tc.wantCode {
				t.Fatalf("码值应为 %d，实为 %d（body=%s）", tc.wantCode, resp.Code, resp.Body)
			}
			var got batch.Result
			if err := json.Unmarshal(resp.Body, &got); err != nil {
				t.Fatalf("响应体不是 BatchResult JSON: %v\n%s", err, resp.Body)
			}
			if got.Outcome != tc.wantOut || got.Succeeded != tc.ok || got.Failed != tc.failed {
				t.Fatalf("结构计数/outcome 不符: %+v", got)
			}
		})
	}
}

// TestBatchImportRejectedByAuth 验证 M4 码族：未鉴权请求在进入批次处理器前被 401 拦截，
// 此时不存在 BatchResult。
func TestBatchImportRejectedByAuth(t *testing.T) {
	a, err := New(DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	a.Router.Add("POST", "/v1/imports", func(c *Ctx) {
		t.Fatal("不应进入批次处理器")
	})
	resp := a.Serve(&Req{Method: "POST", Path: "/v1/imports", Token: "nope"})
	if resp.Code != 401 {
		t.Fatalf("未鉴权应为 401，实为 %d", resp.Code)
	}
}
