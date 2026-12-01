package api

import (
	"encoding/json"
	"time"

	"gosvc/internal/health"
)

// probePaths 是基础设施探针路径：它们不带租户令牌、不经过鉴权/限流链，
// 由 kubelet / 负载均衡直接访问。
var probePaths = map[string]bool{
	"/livez":  true,
	"/readyz": true,
}

// IsProbePath 报告路径是否为存活/就绪探针。
func IsProbePath(method, path string) bool {
	return method == "GET" && probePaths[path]
}

// liveBody 是 /livez 的响应：存活探针只证明进程活着，刻意不查依赖。
type liveBody struct {
	Status string `json:"status"`
	Probe  string `json:"probe"`
}

// LiveHandler 是存活探针处理器：进程能执行到这里就返回 200。
// 数据库断开时它依旧 200 —— 这不是缺陷：依赖可用性归 /readyz，
// liveness 失败的处置是重启进程，而不是摘流量。
func LiveHandler() Handler {
	body, _ := json.Marshal(liveBody{Status: "alive", Probe: "liveness"})
	return func(c *Ctx) {
		c.Resp.Code = 200
		c.Resp.Body = body
	}
}

// readyBody 是 /readyz 的响应：就绪探针跑同一套依赖检查，任一失败即 503。
type readyBody struct {
	Ready     bool              `json:"ready"`
	Probe     string            `json:"probe"`
	TimeoutMS int64             `json:"timeout_ms"`
	Checks    map[string]string `json:"checks"`
}

// ReadyHandler 是就绪探针处理器：并发跑依赖检查（带超时），
// 全部通过返回 200；任一失败/超时返回 503 并带逐项明细。
// 负载均衡/编排器据此把实例摘出端点池，但不重启进程。
func ReadyHandler(checks map[string]health.Check, timeout time.Duration) Handler {
	timeoutMS := timeout.Milliseconds()
	return func(c *Ctx) {
		ok, detail := health.Aggregate(checks, timeout)
		body, err := json.Marshal(readyBody{
			Ready: ok, Probe: "readiness", TimeoutMS: timeoutMS, Checks: detail,
		})
		if err != nil {
			c.Resp.Code = 500
			c.Resp.Body = []byte(`{"ready":false,"probe":"readiness","error":"encode_failed"}`)
			return
		}
		c.Resp.Code = 200
		if !ok {
			c.Resp.Code = 503
		}
		c.Resp.Body = body
	}
}
