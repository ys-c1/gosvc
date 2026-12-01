// Package deps 提供滚动发布实测用的三项示例依赖：db / cache / mq。
//
// 每个依赖在实例启动后经过 ConnectDelay 才“连上”：在此之前 Ping 阻塞、
// 业务闸门判定未就绪。它不依赖任何外部中间件，全部用真实时钟模拟，
// 因此 cmd/evidence 与测试可以在本机真实跑通“新实例还没连上数据库就被放流”。
package deps

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"gosvc/internal/health"
)

// ErrNotConnected 表示依赖连接尚未建立。
var ErrNotConnected = errors.New("dependency not connected")

// Dep 是一个带启动连接延迟的模拟依赖。
type Dep struct {
	name         string
	connectDelay time.Duration

	mu          sync.Mutex
	start       time.Time
	connected   bool
	connectedAt time.Time
}

// New 建一个名为 name、连接延迟为 delay 的依赖；计时从构造时刻开始。
func New(name string, delay time.Duration) *Dep {
	return &Dep{name: name, connectDelay: delay, start: time.Now()}
}

// Name 返回依赖名。
func (d *Dep) Name() string { return d.name }

// ConnectDelay 返回配置的连接延迟。
func (d *Dep) ConnectDelay() time.Duration { return d.connectDelay }

// Reset 把连接计时清零（模拟实例重启后重新连依赖）。
func (d *Dep) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.start = time.Now()
	d.connected = false
	d.connectedAt = time.Time{}
}

// Connected 在连接延迟过后返回 true（惰性建立连接）。
func (d *Dep) Connected() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.connected && time.Since(d.start) >= d.connectDelay {
		d.connected = true
		d.connectedAt = time.Now()
	}
	return d.connected
}

// ConnectedAt 返回连接建立时刻（未连接时为零值）。
func (d *Dep) ConnectedAt() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.connectedAt
}

// Ping 是 health.Check 形态：未连上时阻塞等待连接完成；
// 上层 health.Aggregate 的超时会在 timeout 到达时把本轮判为 timeout。
func (d *Dep) Ping() error {
	deadline := time.Now().Add(d.connectDelay + 50*time.Millisecond)
	for time.Now().Before(deadline) {
		if d.Connected() {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return fmt.Errorf("%s: %w", d.name, ErrNotConnected)
}

// PingNow 不阻塞：未连上立即返回错误（供业务闸门/快速判定使用）。
func (d *Dep) PingNow() error {
	if d.Connected() {
		return nil
	}
	return fmt.Errorf("%s: %w", d.name, ErrNotConnected)
}

// Fleet 是示例依赖三项：数据库、缓存、消息队列。
type Fleet struct {
	DB    *Dep
	Cache *Dep
	MQ    *Dep
}

// NewFleet 用三项各自的连接延迟建依赖集。
func NewFleet(dbDelay, cacheDelay, mqDelay time.Duration) *Fleet {
	return &Fleet{
		DB:    New("db", dbDelay),
		Cache: New("cache", cacheDelay),
		MQ:    New("mq", mqDelay),
	}
}

// Checks 返回可直接传给 health.NewChecker/Aggregate 的检查表（三项）。
func (f *Fleet) Checks() map[string]health.Check {
	return map[string]health.Check{
		"db":    f.DB.Ping,
		"cache": f.Cache.Ping,
		"mq":    f.MQ.Ping,
	}
}

// AllConnected 报告三项是否全部连上（就绪判定的物理基础）。
func (f *Fleet) AllConnected() bool {
	return f.DB.Connected() && f.Cache.Connected() && f.MQ.Connected()
}

// FirstNotReady 返回第一个尚未连上的依赖名；全部连上返回空串。
// 遍历顺序固定为 db -> cache -> mq，保证错误归因确定。
func (f *Fleet) FirstNotReady() string {
	if !f.DB.Connected() {
		return f.DB.Name()
	}
	if !f.Cache.Connected() {
		return f.Cache.Name()
	}
	if !f.MQ.Connected() {
		return f.MQ.Name()
	}
	return ""
}

// Reset 重置全部三项（模拟整实例重启）。
func (f *Fleet) Reset() {
	f.DB.Reset()
	f.Cache.Reset()
	f.MQ.Reset()
}
