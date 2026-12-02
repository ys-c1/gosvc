// Package model 放服务端共用的请求、响应与上下文类型。
package model

import (
	"errors"
	"net/url"
)

var (
	ErrBadRequest = errors.New("参数非法")
	ErrConflict   = errors.New("幂等键冲突")
	ErrAborted    = errors.New("请求已被中间件终止")
)

// Req 是一次请求。
type Req struct {
	Method   string
	Path     string
	RawQuery string
	Query    url.Values
	Tenant   string
	Token    string
	Body     []byte
	Vars     map[string]string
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
}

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
