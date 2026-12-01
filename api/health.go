package api

import (
	"encoding/json"

	"gosvc/internal/health"
)

// readyBody 是 /readyz 的自证健康报文：状态是三段之一，
// 启动瞬间首轮检查未完成时 state 恒为 "unknown"。
type readyBody struct {
	State       string            `json:"state"`
	Reason      string            `json:"reason,omitempty"`
	Round       int               `json:"round"`
	TotalChecks int               `json:"total_checks"`
	Passed      int               `json:"passed"`
	Checks      map[string]string `json:"checks,omitempty"`
}

// HealthzHandler 是存活探针：进程还在跑就 200。
// 依赖连不上属于就绪问题（应由 /readyz 摘流），不应触发 liveness 杀实例。
func HealthzHandler() Handler {
	return func(c *Ctx) {
		c.Resp.Code = 200
		c.Resp.Body = []byte(`{"status":"alive"}`)
	}
}

// ReadyHandler 是就绪探针：就绪判定 = 依赖检查全过。
//
//	ready       -> HTTP 200，state=ready
//	unknown     -> HTTP 503，state=unknown（首轮检查未完成，不是不健康）
//	unhealthy   -> HTTP 503，state=unhealthy，并带失败/超时明细
//
// 无论哪种非 ready 状态，响应头 X-Ready-State 都显式给出三段状态，
// 避免调用方只看 HTTP 码把 unknown 与 unhealthy 混为一谈。
func ReadyHandler(tr *health.Tracker) Handler {
	return func(c *Ctx) {
		st, last := tr.Snapshot()
		body := readyBody{State: string(st)}
		if c.Resp.Headers == nil {
			c.Resp.Headers = map[string]string{}
		}
		c.Resp.Headers["X-Ready-State"] = string(st)

		switch st {
		case health.StateReady:
			c.Resp.Code = 200
		case health.StateUnknown:
			c.Resp.Code = 503
			body.Reason = "checks_pending: first dependency round has not completed"
		case health.StateUnhealthy:
			c.Resp.Code = 503
			body.Reason = "dependency_check_failed"
		}
		if last != nil {
			body.Round = last.Round
			body.TotalChecks = last.Total
			body.Passed = last.Passed
			body.Checks = last.Checks
		}
		b, err := json.Marshal(body)
		if err != nil {
			c.Resp.Code = 500
			c.Resp.Body = []byte(`{"state":"unhealthy","reason":"encode_failed"}`)
			return
		}
		c.Resp.Body = b
	}
}
