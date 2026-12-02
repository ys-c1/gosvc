// Package link 是下游桩：六个调用原样保留，每处都会产生一条账本记录。
//
// 这些下游客户端不知道请求上下文，也不检查取消——和现实中已经投入
// 使用的下游客户端一样。要挡住取消后继续写，只能在调用处查。
//
// HandlerNoCheck 是当前有缺陷的形态：取消只落在 Ctx 上，处理器从不查，
// 所以客户端断开后六处下游照常执行。HandlerChecked 是修正形态：每处
// 写之前都做一次判空 + Err() + 分支。
package link

import (
	"fmt"

	"gosvc/internal/model"
)

// Site 是一处下游副作用的调用点。Writes 恒为 true：能留下记录才算副作用。
type Site int

const (
	LedgerInsert Site = iota // ① 写订单台账
	HoldInsert               // ② 冻结库存
	ErpSubmit                // ③ 报 ERP
	PluginGift               // ④ 触发插件赠送
	NotifyOutbox             // ⑤ 通知外部队列
	AuditInsert              // ⑥ 写审计
)

// AllSites 按调用顺序列出六处。
var AllSites = []Site{LedgerInsert, HoldInsert, ErpSubmit, PluginGift, NotifyOutbox, AuditInsert}

func (s Site) String() string {
	switch s {
	case LedgerInsert:
		return "ledger_insert"
	case HoldInsert:
		return "hold_insert"
	case ErpSubmit:
		return "erp_submit"
	case PluginGift:
		return "plugin_gift"
	case NotifyOutbox:
		return "notify_outbox"
	case AuditInsert:
		return "audit_insert"
	}
	return fmt.Sprintf("site(%d)", int(s))
}

// Writes 报告该处是否产生副作用。六处全部产生，所以必须检查的集合就是它们。
func (s Site) Writes() bool { return true }

// 下游入口，测试可替换。
var (
	Ledger  = func(req *model.Req, order string) error { return nil }
	Hold    = func(req *model.Req, order string, qty int) error { return nil }
	ERPSync = func(req *model.Req, order string) error { return nil }
	Plugin  = func(req *model.Req, order string) error { return nil }
	Notify  = func(req *model.Req, order string) error { return nil }
	Audit   = func(req *model.Req, order string) error { return nil }
)

// Observer 非 nil 时，每次下游调用记一笔（测试观测用）。
var Observer func(s Site, req *model.Req)

// CheckObserver 非 nil 时，每次取消检查记一笔（测试观测用）。
var CheckObserver func(c *model.Ctx)

// invoke 记录并执行一处下游调用；六处各出现一次，不检查取消。
func invoke(s Site, c *model.Ctx, order string) error {
	if Observer != nil {
		Observer(s, c.Req)
	}
	switch s {
	case LedgerInsert:
		return Ledger(c.Req, order)
	case HoldInsert:
		return Hold(c.Req, order, 2)
	case ErpSubmit:
		return ERPSync(c.Req, order)
	case PluginGift:
		return Plugin(c.Req, order)
	case NotifyOutbox:
		return Notify(c.Req, order)
	case AuditInsert:
		return Audit(c.Req, order)
	}
	return nil
}

// CanWrite 是每处写前的取消检查：判空 + Err() + 分支。
// 未绑定取消上下文（nil）时视为未取消，这条判空本身就是成本。
func CanWrite(c *model.Ctx) bool {
	if CheckObserver != nil {
		CheckObserver(c)
	}
	ctx := c.CancelCtx()
	if ctx == nil {
		return true
	}
	return ctx.Err() == nil
}

// stop 在发现取消时终止后续写入，499 表示客户端已断开。
func stop(c *model.Ctx) {
	c.Abort(499)
}

// HandlerNoCheck 是有缺陷的处理器：六处写入不查取消，取消后照常跑完。
func HandlerNoCheck(c *model.Ctx) {
	order := c.Req.Vars["id"]
	_ = invoke(LedgerInsert, c, order)
	_ = invoke(HoldInsert, c, order)
	_ = invoke(ErpSubmit, c, order)
	_ = invoke(PluginGift, c, order)
	_ = invoke(NotifyOutbox, c, order)
	_ = invoke(AuditInsert, c, order)
	c.Resp.Body = []byte("paid " + order)
}

// HandlerChecked 是修正后的处理器：每处写之前都查取消。
func HandlerChecked(c *model.Ctx) {
	order := c.Req.Vars["id"]
	if !CanWrite(c) {
		stop(c)
		return
	}
	_ = invoke(LedgerInsert, c, order)
	if !CanWrite(c) {
		stop(c)
		return
	}
	_ = invoke(HoldInsert, c, order)
	if !CanWrite(c) {
		stop(c)
		return
	}
	_ = invoke(ErpSubmit, c, order)
	if !CanWrite(c) {
		stop(c)
		return
	}
	_ = invoke(PluginGift, c, order)
	if !CanWrite(c) {
		stop(c)
		return
	}
	_ = invoke(NotifyOutbox, c, order)
	if !CanWrite(c) {
		stop(c)
		return
	}
	_ = invoke(AuditInsert, c, order)
	c.Resp.Body = []byte("paid " + order)
}
