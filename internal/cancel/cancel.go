// Package cancel 模拟上游取消：每次请求一个 Upstream，内部就是
// net/http 里 Request.Context() 的那套 Done()/Err()。
//
// 取消传播到本服务后，只有调用处主动查 ctx.Err() 才会停下；
// 下游客户端本身不知道怎么查，也不会自己停。
package cancel

import (
	"context"

	"gosvc/internal/model"
)

// Upstream 是一次请求的上游取消句柄。
type Upstream struct {
	ctx    context.Context
	cancel context.CancelFunc
	at     string // 取消发生在第几处调用之后；空串表示未标定
}

// New 建一个可主动取消的上游。
func New() *Upstream {
	ctx, c := context.WithCancel(context.Background())
	return &Upstream{ctx: ctx, cancel: c}
}

// NewCanceled 建一个已经取消的上游（真实取消路径的等价物）。
func NewCanceled() *Upstream {
	u := New()
	u.Cancel()
	return u
}

// Ctx 返回挂在 Ctx 里的那个 context。
func (u *Upstream) Ctx() context.Context { return u.ctx }

// Flipped 报告是否已取消。
func (u *Upstream) Flipped() bool { return u.ctx.Err() != nil }

// Err 等价于 ctx.Err()：取消后返回 context.Canceled，否则 nil。
func (u *Upstream) Err() error { return u.ctx.Err() }

// Cancel 取消本次请求。
func (u *Upstream) Cancel() { u.cancel() }

// At 报告取消发生在哪处调用之后。
func (u *Upstream) At() string { return u.at }

// SetAt 标定取消发生在哪处调用之后。
func (u *Upstream) SetAt(site string) { u.at = site }

// Bind 把上游挂进 Ctx，等价于 HTTP 层把 Request.Context() 传进来。
func (u *Upstream) Bind(c *model.Ctx) { c.WithCancel(u.ctx) }

// Get 从 Ctx 读出绑定的上游 context；没有绑定时为 nil。
func Get(c *model.Ctx) context.Context {
	if c == nil {
		return nil
	}
	return c.CancelCtx()
}
