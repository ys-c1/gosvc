// Package httpsrv 把进程内的 api.App 适配成真实 net/http 处理器，
// 让 /livez、/readyz 能被 kubelet / 负载均衡以真实 HTTP 探针访问。
package httpsrv

import (
	"io"
	"net/http"

	"gosvc/api"
	"gosvc/internal/model"
)

// Handler 返回一个把 HTTP 请求翻译为进程内 Req/Resp 的 http.Handler。
// 探针路径的鉴权/限流旁路在 api.App.Serve 内部完成。
func Handler(app *api.App) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := &model.Req{
			Method: r.Method,
			Path:   r.URL.Path,
			Body:   body,
			Token:  r.Header.Get("Authorization"),
		}
		// 兼容 ?token= 之类的简单探针/调用方式。
		if t := r.URL.Query().Get("token"); t != "" && req.Token == "" {
			req.Token = t
		}
		resp := app.Serve(req)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(resp.Code)
		_, _ = w.Write(resp.Body)
	})
	return mux
}
