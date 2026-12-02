// Package logx 是落盘日志路径：请求体在这里写进 sink。
// 它与 render 的展示路径互不相干——展示层脱敏管不到这里。
package logx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"gosvc/internal/model"
)

// Logger 把请求日志以 JSON 行写入 sink，一行一条。
type Logger struct {
	mu sync.Mutex
	w  io.Writer
}

// New 建日志器。
func New(w io.Writer) *Logger { return &Logger{w: w} }

// write 落一行：{"req_id":"1","path":"/orders/42/pay","body":{...}}
func (l *Logger) write(reqID, path string, body []byte) {
	var buf bytes.Buffer
	buf.WriteString(`{"req_id":`)
	fmt.Fprintf(&buf, "%q", reqID)
	buf.WriteString(`,"path":`)
	fmt.Fprintf(&buf, "%q", path)
	buf.WriteString(`,"body":`)
	if json.Valid(body) {
		buf.Write(body)
	} else {
		fmt.Fprintf(&buf, "%q", body)
	}
	buf.WriteByte('\n')
	l.mu.Lock()
	_, _ = l.w.Write(buf.Bytes())
	l.mu.Unlock()
}

// RawMiddleware 复现现状缺陷：整包打印请求体，原值落盘。
func (l *Logger) RawMiddleware() model.Middleware {
	return l.middleware(nil)
}

// Middleware 是整改后的打点：落盘前用 maskFn 处理请求体，业务处理仍拿原值。
func (l *Logger) Middleware(maskFn func([]byte) []byte) model.Middleware {
	return l.middleware(maskFn)
}

func (l *Logger) middleware(maskFn func([]byte) []byte) model.Middleware {
	return func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			body := c.Req.Body
			if maskFn != nil {
				body = maskFn(body)
			}
			l.write(c.Get("req_id"), c.Req.Path, body)
			next(c)
		}
	}
}
