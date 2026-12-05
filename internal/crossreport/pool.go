package crossreport

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// ConnEvent 是一次连接生命周期事件，用于逐条还原连接占用。
type ConnEvent struct {
	Seq        int64   `json:"seq"`
	RelMS      float64 `json:"rel_ms"` // 相对事件日志创建时刻
	Phase      string  `json:"phase"`  // acquire_begin|acquired|release|acquire_timeout
	Experiment string  `json:"experiment"`
	Mode       string  `json:"mode"`
	DBID       string  `json:"db_id"`
	ReportID   string  `json:"report_id"`
	PoolCap    int     `json:"pool_cap"`
	Active     int     `json:"active,omitempty"`
	Peak       int     `json:"peak,omitempty"`
	WaitMS     float64 `json:"wait_ms,omitempty"`
}

// EventLog 是并发安全的连接事件收集器。
type EventLog struct {
	mu     sync.Mutex
	events []ConnEvent
	seq    int64
	t0     time.Time
}

// NewEventLog 创建事件日志。
func NewEventLog() *EventLog { return &EventLog{t0: time.Now()} }

// Append 记录一个事件。
func (l *EventLog) Append(e ConnEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	e.Seq = l.seq
	e.RelMS = float64(time.Since(l.t0).Nanoseconds()) / 1e6
	l.events = append(l.events, e)
}

// All 返回事件副本。
func (l *EventLog) All() []ConnEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]ConnEvent, len(l.events))
	copy(out, l.events)
	return out
}

// WriteJSONL 把事件逐条写成 JSONL。
func (l *EventLog) WriteJSONL(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, e := range l.All() {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	return nil
}

// Conn 是从 Pool 借出的一条连接（模拟 database/sql 的 *sql.Conn 生命周期）。
type Conn struct {
	pool       *Pool
	id         int64
	experiment string
	mode       string
	reportID   string
}

// Release 归还连接并记录带上下文标签的 release 事件。
func (c *Conn) Release() { c.pool.release(c) }

var connID atomic.Int64

// Pool 是单个库的仪表化连接池：容量由带缓冲信号量实现，
// 持有计数与峰值由互斥量/原子量维护。
type Pool struct {
	db  DBID
	cap int
	sem chan struct{}
	ev  *EventLog
	// meter 可选：挂到 PoolSet 后，借还在池临界区内同步更新跨池全局峰值。
	meter *PoolSet

	mu     sync.Mutex
	active int
	peak   int
}

// NewPool 创建容量 cap 的池。
func NewPool(db DBID, cap int, ev *EventLog) *Pool {
	if cap <= 0 {
		cap = 1
	}
	return &Pool{db: db, cap: cap, sem: make(chan struct{}, cap), ev: ev}
}

// DB 返回池对应的库。
func (p *Pool) DB() DBID { return p.db }

// Cap 返回池容量。
func (p *Pool) Cap() int { return p.cap }

// PeakActive 返回本池历史峰值活跃连接数（自上次 ResetPeak）。
func (p *Pool) PeakActive() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peak
}

// Active 返回当前活跃连接数。
func (p *Pool) Active() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active
}

// ResetPeak 清零峰值计数（矩阵每个格子前调用）。
func (p *Pool) ResetPeak() {
	p.mu.Lock()
	p.peak = 0
	p.mu.Unlock()
}

// Acquire 在 ctx 内借一条连接；池满且 ctx 超时/取消时返回错误并记录排队超时事件。
func (p *Pool) Acquire(ctx context.Context, experiment, mode, reportID string) (*Conn, error) {
	t0 := time.Now()
	p.ev.Append(ConnEvent{
		Phase: "acquire_begin", Experiment: experiment, Mode: mode,
		DBID: string(p.db), ReportID: reportID, PoolCap: p.cap,
	})
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		wait := float64(time.Since(t0).Nanoseconds()) / 1e6
		p.ev.Append(ConnEvent{
			Phase: "acquire_timeout", Experiment: experiment, Mode: mode,
			DBID: string(p.db), ReportID: reportID, PoolCap: p.cap, WaitMS: wait,
		})
		return nil, ctx.Err()
	}
	wait := float64(time.Since(t0).Nanoseconds()) / 1e6
	p.mu.Lock()
	p.active++
	if p.active > p.peak {
		p.peak = p.active
	}
	active, peak := p.active, p.peak
	p.mu.Unlock()
	if p.meter != nil {
		p.meter.addTotal(1)
	}
	p.ev.Append(ConnEvent{
		Phase: "acquired", Experiment: experiment, Mode: mode,
		DBID: string(p.db), ReportID: reportID, PoolCap: p.cap,
		Active: active, Peak: peak, WaitMS: wait,
	})
	return &Conn{pool: p, id: connID.Add(1), experiment: experiment, mode: mode, reportID: reportID}, nil
}

func (p *Pool) release(c *Conn) {
	p.mu.Lock()
	p.active--
	active := p.active
	peak := p.peak
	p.mu.Unlock()
	if p.meter != nil {
		p.meter.addTotal(-1)
	}
	<-p.sem
	p.ev.Append(ConnEvent{
		Phase: "release", Experiment: c.experiment, Mode: c.mode,
		DBID: string(p.db), ReportID: c.reportID, PoolCap: p.cap,
		Active: active, Peak: peak,
	})
}

// PoolSet 持有五个库的池，并维护跨池的全局同时占用峰值。
type PoolSet struct {
	pools map[DBID]*Pool
	ev    *EventLog

	totalActive atomic.Int64
	totalPeak   atomic.Int64
}

// NewPoolSet 为目录中每个库建一个容量 capPerDB 的池，并挂接全局峰值计量。
func NewPoolSet(capPerDB int, ev *EventLog) *PoolSet {
	ps := &PoolSet{pools: map[DBID]*Pool{}, ev: ev}
	for _, d := range DBCatalog {
		p := NewPool(d.ID, capPerDB, ev)
		p.meter = ps
		ps.pools[d.ID] = p
	}
	return ps
}

// Pool 取某个库的池。
func (ps *PoolSet) Pool(db DBID) *Pool { return ps.pools[db] }

// ResetPeaks 清零所有池与全局峰值。
func (ps *PoolSet) ResetPeaks() {
	ps.totalActive.Store(0)
	ps.totalPeak.Store(0)
	for _, p := range ps.pools {
		p.ResetPeak()
	}
}

// TotalPeak 返回跨所有池的全局同时占用峰值。
func (ps *PoolSet) TotalPeak() int64 { return ps.totalPeak.Load() }

// addTotal 在池借还临界区内更新全局活跃数与峰值。
func (ps *PoolSet) addTotal(delta int64) {
	a := ps.totalActive.Add(delta)
	for {
		peak := ps.totalPeak.Load()
		if a <= peak || ps.totalPeak.CompareAndSwap(peak, a) {
			break
		}
	}
}

// PeakPerDB 返回每池峰值的快照。
func (ps *PoolSet) PeakPerDB() map[string]int {
	out := map[string]int{}
	for id, p := range ps.pools {
		out[string(id)] = p.PeakActive()
	}
	return out
}
