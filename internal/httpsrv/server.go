// Package httpsrv 把 api.App 的进程内路由桥到真实 net/http 监听，
// 让滚动发布证据可以用真实 HTTP 请求 / 真实轮询 /readyz 来实测。
package httpsrv

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"

	"gosvc/api"
	"gosvc/internal/deps"
	"gosvc/internal/model"
)

// Server 包装 http.Server。
type Server struct {
	http *http.Server
}

// New 在 addr（如 "127.0.0.1:0"）上建桥接服务器；调用方负责 Listen+Serve。
func New(app *api.App, addr string) *Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("X-Token")
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			token = strings.TrimPrefix(auth, "Bearer ")
		}
		req := &model.Req{
			Method: r.Method,
			Path:   r.URL.Path,
			Token:  token,
		}
		resp := app.Serve(req)
		for k, v := range resp.Headers {
			w.Header().Set(k, v)
		}
		if resp.Code == 0 {
			resp.Code = http.StatusOK
		}
		w.WriteHeader(resp.Code)
		_, _ = w.Write(resp.Body)
	})
	return &Server{
		http: &http.Server{
			Addr:              addr,
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
		},
	}
}

// Serve 在已监听的 listener 上服务（通常 go srv.Serve(lis)）。
func (s *Server) Serve(lis net.Listener) error { return s.http.Serve(lis) }

// Shutdown 优雅关闭。
func (s *Server) Shutdown(ctx context.Context) error { return s.http.Shutdown(ctx) }

// RegisterOrderRoute 注册 POST /orders/:id/pay：
// 三项依赖未全部连上时返回 503 并点名未就绪依赖——
// 这正是“新实例还没连上数据库就被放流”时业务侧看到的错误。
func RegisterOrderRoute(app *api.App, fleet *deps.Fleet) {
	app.Router.Add("POST", "/orders/:id/pay", func(c *api.Ctx) {
		if name := fleet.FirstNotReady(); name != "" {
			c.Resp.Code = http.StatusServiceUnavailable
			c.Resp.Headers = map[string]string{"Content-Type": "application/json"}
			b, _ := json.Marshal(map[string]string{
				"error":      "dependency_not_ready",
				"dependency": name,
				"message":    "instance admitted before dependencies connected",
			})
			c.Resp.Body = b
			return
		}
		c.Set("order", c.Req.Vars["id"])
		c.Resp.Code = http.StatusOK
		c.Resp.Headers = map[string]string{"Content-Type": "text/plain; charset=utf-8"}
		c.Resp.Body = []byte("paid " + c.Req.Vars["id"])
	})
}
