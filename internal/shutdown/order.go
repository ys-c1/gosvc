// Package shutdown 把优雅停机的【顺序】写成可测试的编排，并提供真实回环套接字
// 上的长轮询顺序证据（见 live.go）。
//
// 核心命题：停机必须「先关监听（含摘流量/宣布），再排空在途连接」。
// 反过来「先在旧在途计数上排空、最后才关监听」时，监听在整个排空窗口内仍然
// 接受新连接；而长轮询又不进旧计数，于是宣布停机之后建立的长连接必然落在
// 拆连截止之后被强切——这正是题面 9.05 宣布、9.06 仍接入的机制。
package shutdown

import (
	"time"

	"gosvc/internal/health"
)

// ListenerCloser 抽象监听套接字的关闭。*net.TCPListener、net.Listener 包装均可满足。
type ListenerCloser interface {
	Close() error
}

// Order 标识停机顺序。
type Order string

const (
	// OrderCloseFirst 正确顺序：宣布/摘流 → 关监听 → 排空全部连接台账。
	OrderCloseFirst Order = "close-listener-then-drain"
	// OrderDrainFirst 事故反序：先等旧在途计数 → 关监听。
	OrderDrainFirst Order = "drain-counter-then-close-listener"
)

// Result 记录一次停机编排的时序与结果，供证据 JSON 与断言使用。
type Result struct {
	Order            Order         `json:"order"`
	AnnouncedAt      time.Time     `json:"announced_at"`
	ListenerClosedAt time.Time     `json:"listener_closed_at,omitempty"`
	DrainStartedAt   time.Time     `json:"drain_started_at,omitempty"`
	DrainEndedAt     time.Time     `json:"drain_ended_at,omitempty"`
	DrainTimeout     time.Duration `json:"drain_timeout"`
	Drained          bool          `json:"drained"`
	TrackedRemaining int           `json:"tracked_remaining"`
	CounterInflight  int           `json:"counter_inflight,omitempty"`
	ListenerCloseErr string        `json:"listener_close_err,omitempty"`
}

// CloseListenerThenDrain 实现正确顺序。
//
//  1. announce：把健康状态置为 not-ready 并通知网关/注册中心摘流（题面的「宣布停机」
//     必须与摘流同时发生，单独宣布而网关仍转发没有意义）；
//  2. ln.Close：关闭监听套接字，内核不再接受新连接（已在三次握手队列里的连接由
//     Accept 返回后进入在册集合，数量因此被冻结）；
//  3. tr.Wait(timeout)：等待【全部】在册连接——长轮询必须用 Tracker.Acquire 登记——
//     直到清零或到达排空上限。上限必须按最长在途轮询时长反解（见 drainlab）。
func CloseListenerThenDrain(announce func(), ln ListenerCloser, tr *health.Tracker, timeout time.Duration) Result {
	r := Result{Order: OrderCloseFirst, DrainTimeout: timeout}
	if announce != nil {
		announce()
	}
	r.AnnouncedAt = time.Now()

	if ln != nil {
		if err := ln.Close(); err != nil {
			r.ListenerCloseErr = err.Error()
		}
	}
	r.ListenerClosedAt = time.Now()

	r.DrainStartedAt = time.Now()
	r.Drained = tr.Wait(timeout)
	r.DrainEndedAt = time.Now()
	r.TrackedRemaining = tr.Active()
	return r
}

// DrainCounterThenCloseListener 复现题面里的反序流程：
// 先在 health.Drain 的【短请求在途计数】上等待（长轮询不调用 Enter/Leave，
// 对该计数不可见），等待结束后才关闭监听。返回结果里的 CounterInflight 是
// 旧计数视角；TrackedRemaining 若传入 Tracker 可对照真实连接数（调用方通常
// 会为长轮询另建台账但不把它接进这条反序流程，以还原事故）。
func DrainCounterThenCloseListener(d *health.Drain, announce func(), ln ListenerCloser, timeout time.Duration) Result {
	r := Result{Order: OrderDrainFirst, DrainTimeout: timeout}
	if announce != nil {
		announce()
	}
	r.AnnouncedAt = time.Now()

	r.DrainStartedAt = time.Now()
	r.Drained = d.Wait(timeout)
	r.DrainEndedAt = time.Now()
	r.CounterInflight = d.Inflight()

	if ln != nil {
		if err := ln.Close(); err != nil {
			r.ListenerCloseErr = err.Error()
		}
	}
	r.ListenerClosedAt = time.Now()
	return r
}
