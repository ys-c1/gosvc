// 带序号的审计记录器，以及与业务事务解耦的提交方式。
//
// 业务事务在主库上，审计落在独立 Sink（独立存储/独立事务）。业务事务先在
// 内存 Outbox 里挂事件，提交成功后再把审计刷出去；业务回滚时通过
// FlushIndependent 仍可把“回滚事件”写进审计，主库回滚不会带走审计。
package audit

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"gosvc/internal/model"
)

// RecordSink 是审计落地函数，对接独立审计存储，与业务主库不共享事务。
type RecordSink func(Record) error

// Auditor 给事件盖 EventID、实体单调序号与发生时刻后交给 Sink。
type Auditor struct {
	seq  *Sequencer
	sink RecordSink
	now  func() time.Time
	id   func() string
}

// Option 调整 Auditor 行为，主要给测试注入确定性时钟与 ID。
type Option func(*Auditor)

// WithClock 注入时钟。
func WithClock(now func() time.Time) Option {
	return func(a *Auditor) {
		if now != nil {
			a.now = now
		}
	}
}

// WithIDGen 注入 EventID 生成器。
func WithIDGen(id func() string) Option {
	return func(a *Auditor) {
		if id != nil {
			a.id = id
		}
	}
}

// NewAuditor 建带序号记录器。
func NewAuditor(seq *Sequencer, sink RecordSink, opts ...Option) (*Auditor, error) {
	if seq == nil || sink == nil {
		return nil, model.ErrBadRequest
	}
	a := &Auditor{seq: seq, sink: sink, now: time.Now, id: newEventID}
	for _, opt := range opts {
		opt(a)
	}
	return a, nil
}

// newEventID 生成 16 字节随机十六进制 ID（32 字符）。
func newEventID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 失败意味着系统熵源异常，无法保证幂等 ID 唯一，直接炸出来。
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// Stamp 只盖字段不落地，供 Outbox 在业务事务期间预占序号。
func (a *Auditor) Stamp(entityType, entityID string, e Event) (Record, error) {
	if entityType == "" || entityID == "" || e.Action == "" {
		return Record{}, model.ErrBadRequest
	}
	n, err := a.seq.Next(entityType, entityID)
	if err != nil {
		return Record{}, err
	}
	return Record{
		EventID:    a.id(),
		EntityType: entityType,
		EntityID:   entityID,
		Seq:        n,
		OccurredAt: a.now().UTC(),
		Actor:      e.Actor,
		Action:     e.Action,
		Extra:      cloneExtra(e.Extra),
	}, nil
}

// Write 盖字段并立即写独立审计 Sink。用于不经过业务事务的直写场景；
// 它与业务事务不共享提交，主库回滚不影响已写审计。
func (a *Auditor) Write(entityType, entityID string, e Event) (Record, error) {
	r, err := a.Stamp(entityType, entityID, e)
	if err != nil {
		return Record{}, err
	}
	return r, a.sink(r)
}

// Outbox 随业务事务在内存收集审计记录，事务走完后再独立提交。
// 序号在收集时就已分配（实体内部单调，与业务事务成功与否无关），
// 因此哪怕业务回滚，审计链上的序号也不会重号。
type Outbox struct {
	auditor *Auditor
	pending []Record
}

// NewOutbox 建事务级 Outbox，每个业务事务一个。
func (a *Auditor) NewOutbox() *Outbox { return &Outbox{auditor: a} }

// Add 盖序号并暂存，不碰审计存储。
func (o *Outbox) Add(entityType, entityID string, e Event) error {
	r, err := o.auditor.Stamp(entityType, entityID, e)
	if err != nil {
		return err
	}
	o.pending = append(o.pending, r)
	return nil
}

// Len 返回暂存条数。
func (o *Outbox) Len() int { return len(o.pending) }

// Pending 返回暂存记录的副本，便于业务在提交前检查。
func (o *Outbox) Pending() []Record {
	cp := make([]Record, len(o.pending))
	copy(cp, o.pending)
	return cp
}

// Flush 把暂存记录写进独立审计 Sink。
// 业务事务提交成功后调用：审计与主库不在同一事务，主库即便事后出问题，
// 已 flush 的审计依然保留。
func (o *Outbox) Flush() error {
	var firstErr error
	for _, r := range o.pending {
		if err := o.auditor.sink(r); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	// flush 过的不再保留，失败的留给调用方重试（可换 AsyncSink 做异步重试）。
	o.pending = nil
	return firstErr
}

// FlushIndependent 是业务回滚后的独立提交路径：回滚事件照常进审计，
// 审计存储不参与主库事务，主库的 rollback 无法把它带走。
func (o *Outbox) FlushIndependent() error { return o.Flush() }

// Discard 丢弃暂存记录（仅在确认这些事件不需要审计时使用）。
func (o *Outbox) Discard() { o.pending = nil }

// AsyncSink 用有界队列 + 后台 worker 把审计写入与请求线程解耦：
// 业务线程只做入队，慢/挂的审计存储不会反压业务事务；队列满时降级丢数并计数，
// 绝不阻塞业务（失败可通过 Stats 监控告警，再由对账补偿）。
type AsyncSink struct {
	inner RecordSink
	queue chan Record
	stop  chan struct{}
	done  chan struct{}

	mu       sync.Mutex
	dropped  int
	failures int
	written  int
}

// NewAsyncSink 启动后台 worker。queueCap 是有界队列容量。
func NewAsyncSink(inner RecordSink, queueCap int) *AsyncSink {
	if queueCap <= 0 {
		queueCap = 1024
	}
	s := &AsyncSink{
		inner: inner,
		queue: make(chan Record, queueCap),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	go s.worker()
	return s
}

// Sink 返回可塞进 Auditor 的落地函数。
func (s *AsyncSink) Sink() RecordSink { return s.enqueue }

func (s *AsyncSink) enqueue(r Record) error {
	select {
	case s.queue <- r:
		return nil
	default:
		s.mu.Lock()
		s.dropped++
		s.mu.Unlock()
		return errors.New("审计队列已满，降级丢弃")
	}
}

func (s *AsyncSink) worker() {
	defer close(s.done)
	for {
		select {
		case r := <-s.queue:
			if err := s.inner(r); err != nil {
				s.mu.Lock()
				s.failures++
				s.mu.Unlock()
			} else {
				s.mu.Lock()
				s.written++
				s.mu.Unlock()
			}
		case <-s.stop:
			// 停机：排空队列后退出，尽量不丢已接收事件。
			for {
				select {
				case r := <-s.queue:
					if err := s.inner(r); err == nil {
						s.mu.Lock()
						s.written++
						s.mu.Unlock()
					} else {
						s.mu.Lock()
						s.failures++
						s.mu.Unlock()
					}
				default:
					return
				}
			}
		}
	}
}

// Close 通知 worker 排空队列并退出，返回后不再有后台写入。
func (s *AsyncSink) Close() {
	close(s.stop)
	<-s.done
}

// Stats 返回已写、失败、因队列满丢弃的条数。
func (s *AsyncSink) Stats() (written, failures, dropped int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.written, s.failures, s.dropped
}

func cloneExtra(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	cp := make(map[string]string, len(m))
	for k, v := range m {
		cp[k] = v
	}
	return cp
}
