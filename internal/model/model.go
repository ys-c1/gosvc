// Package model 放服务端共用的请求、响应与上下文类型。
package model

import (
	"context"
	"errors"
)

var (
	ErrBadRequest = errors.New("参数非法")
	ErrConflict   = errors.New("幂等键冲突")
	ErrAborted    = errors.New("请求已被中间件终止")
)

// Req 是一次请求。
type Req struct {
	Method string
	Path   string
	Tenant string
	Token  string
	Body   []byte
	Vars   map[string]string
}

// Resp 是一次响应。
type Resp struct {
	Code int
	Body []byte
}

// Ctx 在中间件与处理器之间传递状态。
type Ctx struct {
	Req     *Req
	Resp    *Resp
	aborted bool
	kv      map[string]string
	// cancel 是上游传下来的取消上下文，等价于 net/http 里
	// Request.Context()：调用处查 Err() 即可。只读；未绑定时为 nil，
	// 调用处遇到 nil 视为未取消（判空是这段逻辑的成本之一）。
	cancel context.Context
}

// WithCancel 绑定上游取消上下文。
func (c *Ctx) WithCancel(ctx context.Context) *Ctx {
	c.cancel = ctx
	return c
}

// CancelCtx 返回上游取消上下文；未绑定时为 nil。
func (c *Ctx) CancelCtx() context.Context { return c.cancel }

// NewCtx 建上下文。
func NewCtx(r *Req) *Ctx {
	return &Ctx{Req: r, Resp: &Resp{Code: 200}, kv: map[string]string{}}
}

// Set 写一个键值。
func (c *Ctx) Set(k, v string) { c.kv[k] = v }

// Get 读一个键值。
func (c *Ctx) Get(k string) string { return c.kv[k] }

// Abort 终止后续处理并给出状态码。
func (c *Ctx) Abort(code int) {
	c.aborted = true
	c.Resp.Code = code
}

// Aborted 报告是否已终止。
func (c *Ctx) Aborted() bool { return c.aborted }

// Handler 是处理器。
type Handler func(*Ctx)

// Middleware 包装处理器。
type Middleware func(Handler) Handler
