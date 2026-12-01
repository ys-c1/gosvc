// Package pool 用虚拟时钟仿真连接池与数据库重启，验证探活策略。
//
// 场景：夜里建好连接，凌晨数据库重启一轮，池子收不到通知，
// 早上第一批请求拿到死连接成片报错，重试（已换新连接）则成功。
package pool

import "fmt"

// Clock 是虚拟时钟，单位秒，只能前进。
type Clock struct{ now int64 }

// Now 返回当前虚拟秒。
func (c *Clock) Now() int64 { return c.now }

// Advance 把时钟往前拨 sec 秒。
func (c *Clock) Advance(sec int64) { c.now += sec }

// DB 仿真数据库服务端：登记存活连接，重启即全部作废并写日志。
// 客户端（池）看不到这张表，对应真实世界里对端已没了而本端不知。
type DB struct {
	clock  *Clock
	nextID int
	live   map[int]bool
	log    []string
	pings  int // 累计探活往返数
	Killed int // 最近一次重启作废的连接数
}

// NewDB 建库。
func NewDB(clock *Clock) *DB { return &DB{clock: clock, live: map[int]bool{}} }

// Connect 建立一条新连接（服务端登记为存活）。
func (db *DB) Connect() *Conn {
	db.nextID++
	db.live[db.nextID] = true
	db.log = append(db.log, fmt.Sprintf("t=%ds connect id=%d", db.clock.now, db.nextID))
	return &Conn{id: db.nextID, db: db}
}

// Restart 模拟数据库重启：现存连接全部作废，客户端收不到任何通知。
func (db *DB) Restart() {
	db.Killed = len(db.live)
	db.live = map[int]bool{}
	db.log = append(db.log, fmt.Sprintf("t=%ds restart killed=%d", db.clock.now, db.Killed))
}

// Log 返回数据库日志（建连与重启事件），对账用。
func (db *DB) Log() []string { return db.log }

// Pings 返回累计探活往返数，成本对比用。
func (db *DB) Pings() int { return db.pings }

// Conn 是一条客户端连接；服务端状态变化不会同步给它。
type Conn struct {
	id int
	db *DB
}

// Ping 探活，计一次往返；连接已死返回错误。
func (c *Conn) Ping() error {
	c.db.pings++
	if !c.db.live[c.id] {
		return fmt.Errorf("conn %d: ping: connection closed", c.id)
	}
	return nil
}

// Exec 执行业务 SQL；连接已死返回错误。
func (c *Conn) Exec() error {
	if !c.db.live[c.id] {
		return fmt.Errorf("conn %d: exec: connection closed", c.id)
	}
	return nil
}

// Alive 是服务端视角的存活状态。池本身调不到它，仅供实验对账。
func (c *Conn) Alive() bool { return c.db.live[c.id] }

// Timing 探活时机：连接生命周期里可以安插探活的时刻。
type Timing struct {
	Key  string
	Desc string
}

// Timings 列出全部可用探活时机。
var Timings = []Timing{
	{"checkout", "取出时：借出前 ping 一次，死了就换新的"},
	{"return", "归还时：还回前 ping 一次，死了就丢弃"},
	{"periodic", "空闲定时：后台按间隔轮询池内闲置连接"},
}

// Strategy 探活做法，与 Timings 一一对应；None 是不探活的对照组。
type Strategy int

const (
	None       Strategy = iota // 不探活（对照）
	OnCheckout                 // 对应 Timings[0] 取出时
	OnReturn                   // 对应 Timings[1] 归还时
	Periodic                   // 对应 Timings[2] 空闲定时
)

// Strategies 返回全部探活做法，个数等于探活时机数。
func Strategies() []Strategy {
	s := make([]Strategy, len(Timings))
	for i := range Timings {
		s[i] = Strategy(i + 1)
	}
	return s
}

func (s Strategy) String() string {
	switch s {
	case None:
		return "不探活(对照)"
	case OnCheckout:
		return "取出时探活"
	case OnReturn:
		return "归还时探活"
	case Periodic:
		return "空闲定时探活"
	}
	return "unknown"
}

// Pool 固定大小连接池，探活策略可插拔。
type Pool struct {
	db       *DB
	clock    *Clock
	size     int
	strategy Strategy
	interval int64 // Periodic 的探活间隔（秒）
	nextTick int64
	idle     []*Conn
	Failures int // 业务请求失败数
}

// NewPool 建池并预建 size 条连接（对应夜里建连）。
func NewPool(db *DB, clock *Clock, size int, st Strategy, interval int64) *Pool {
	p := &Pool{db: db, clock: clock, size: size, strategy: st, interval: interval, nextTick: interval}
	for len(p.idle) < size {
		p.idle = append(p.idle, db.Connect())
	}
	return p
}

// Size 返回池内闲置连接数。
func (p *Pool) Size() int { return len(p.idle) }

// DeadIdle 返回池内闲置且已死的连接数（服务端视角，对账用）。
func (p *Pool) DeadIdle() int {
	n := 0
	for _, c := range p.idle {
		if !c.Alive() {
			n++
		}
	}
	return n
}

// checkout 按 FIFO 取一条连接（先建先用，对应早高峰一批请求各拿一条）。
// OnCheckout 策略先探活，死了丢弃再取，必要时新建。
func (p *Pool) checkout() *Conn {
	for {
		fromIdle := len(p.idle) > 0
		var c *Conn
		if fromIdle {
			c = p.idle[0]
			p.idle = p.idle[1:]
		} else {
			c = p.db.Connect()
		}
		if p.strategy == OnCheckout && fromIdle {
			if err := c.Ping(); err != nil {
				continue
			}
		}
		return c
	}
}

// checkin 归还连接；c 为 nil 表示原连接已死被丢弃，补一条新的。
// OnReturn 策略在还回前探活，死了丢弃补新。
func (p *Pool) checkin(c *Conn) {
	if c != nil && p.strategy == OnReturn {
		if err := c.Ping(); err != nil {
			c = nil
		}
	}
	if c == nil {
		c = p.db.Connect()
	}
	p.idle = append(p.idle, c)
}

// Do 跑一次业务请求：取连接、执行、归还。
// 拿到死连接则计一次失败并丢弃它（对应"第一批请求报连接已关闭"）。
func (p *Pool) Do() {
	c := p.checkout()
	if err := c.Exec(); err != nil {
		p.Failures++
		p.checkin(nil)
		return
	}
	p.checkin(c)
}

// Tick 时钟前进后调用：Periodic 策略到间隔就轮询全部闲置连接，
// 死的丢弃并补新，池子始终填满。
func (p *Pool) Tick() {
	if p.strategy != Periodic || p.clock.Now() < p.nextTick {
		return
	}
	p.nextTick = p.clock.Now() + p.interval
	kept := p.idle[:0]
	for _, c := range p.idle {
		if err := c.Ping(); err != nil {
			continue
		}
		kept = append(kept, c)
	}
	p.idle = kept
	for len(p.idle) < p.size {
		p.idle = append(p.idle, p.db.Connect())
	}
}

// Scenario 一次实验的参数。
type Scenario struct {
	Size     int      // 池大小
	IdleSec  int64    // 夜间空闲时长（秒），重启发生在中点
	Requests int      // 早高峰批量请求数
	Interval int64    // Periodic 探活间隔（秒）
	Strategy Strategy // 探活做法
}

// Result 一次实验的结果。
type Result struct {
	Scenario
	Failures   int // 失败请求数
	Pings      int // 探活往返数（成本）
	Killed     int // 数据库日志里重启作废的连接数
	DeadBefore int // 重启后、首批请求前池内留存的死连接数
}

// Run 跑一遍"夜里建连 — 凌晨重启 — 空闲 — 早高峰"场景。
func Run(sc Scenario) Result {
	clock := &Clock{}
	db := NewDB(clock)
	p := NewPool(db, clock, sc.Size, sc.Strategy, sc.Interval)
	half := sc.IdleSec / 2
	advance(clock, p, half)
	db.Restart()
	advance(clock, p, sc.IdleSec-half)
	dead := p.DeadIdle()
	for i := 0; i < sc.Requests; i++ {
		p.Do()
	}
	return Result{
		Scenario:   sc,
		Failures:   p.Failures,
		Pings:      db.Pings(),
		Killed:     db.Killed,
		DeadBefore: dead,
	}
}

// advance 推进虚拟时钟，每秒触发一次 Tick（Periodic 内部按间隔过滤）。
func advance(clock *Clock, p *Pool, sec int64) {
	for i := int64(0); i < sec; i++ {
		clock.Advance(1)
		p.Tick()
	}
}
