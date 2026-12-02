package ringlab

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"gosvc/internal/idem"
	"gosvc/internal/model"
)

// Transport 是一条边的实际调用实现：测试用假传输，cmd 抽检用慢传输，
// 未来可替换为真实 HTTP 客户端。实现必须尊重 ctx 的超时/取消。
type Transport func(ctx context.Context, e Edge, payload []byte) error

// SlowTransport 模拟慢下游：处理时长 latency；当 ctx 先到期时返回 ctx.Err()
// （实验口径 latency=1200ms > timeout=1000ms，故每次都以 DeadlineExceeded 结束）。
func SlowTransport(latency time.Duration) Transport {
	return func(ctx context.Context, _ Edge, _ []byte) error {
		timer := time.NewTimer(latency)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// AttemptResult 是一次真实同步尝试的实测结果。
type AttemptResult struct {
	Attempt    int    `json:"attempt"`
	StartMS    int64  `json:"start_ms"`
	DurationMS int64  `json:"duration_ms"`
	Timeout    bool   `json:"timeout"`
	Err        string `json:"err,omitempty"`
}

// RealtimeResult 是真实时钟超时/重试抽检的结构化结果。
type RealtimeResult struct {
	GroupID       string          `json:"group_id"`
	Edge          string          `json:"edge"`
	TimeoutMS     int64           `json:"timeout_ms"`
	SlowLatencyMS int64           `json:"slow_latency_ms"`
	MaxAttempts   int             `json:"max_attempts"`
	Attempts      []AttemptResult `json:"attempts"`
	ElapsedMS     int64           `json:"elapsed_ms"`
	TimeoutCount  int             `json:"timeout_count"`
	Passed        bool            `json:"passed"`
	Note          string          `json:"note"`
}

// SyncClient 是带超时与重试的同步边调用器（真实时间，用于机理抽检与单测）。
type SyncClient struct {
	Timeout     time.Duration
	MaxAttempts int
	Backoff     time.Duration
	Transport   Transport
	Sink        func(LinkRecord)
}

// NewSyncClient 构造同步客户端。
func NewSyncClient(timeout time.Duration, maxAttempts int, tr Transport, sink func(LinkRecord)) *SyncClient {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	return &SyncClient{Timeout: timeout, MaxAttempts: maxAttempts, Transport: tr, Sink: sink}
}

// Call 对一条边顺序执行最多 MaxAttempts 次尝试；超时或出错才重试。
func (c *SyncClient) Call(ctx context.Context, traceID, groupID string, e Edge, payload []byte) []AttemptResult {
	root := time.Now()
	results := make([]AttemptResult, 0, c.MaxAttempts)
	for a := 1; a <= c.MaxAttempts; a++ {
		startOffset := time.Since(root).Milliseconds()
		start := time.Now()
		actx, cancel := context.WithTimeout(ctx, c.Timeout)
		err := c.Transport(actx, e, payload)
		cancel()
		dur := time.Since(start)
		ar := AttemptResult{
			Attempt:    a,
			StartMS:    startOffset,
			DurationMS: dur.Milliseconds(),
		}
		if err != nil {
			ar.Err = err.Error()
			ar.Timeout = errors.Is(err, context.DeadlineExceeded)
		}
		results = append(results, ar)
		if c.Sink != nil {
			status := StatusOK
			kind := KindSyncProbe
			if ar.Timeout {
				status = StatusTimeout
			} else if err != nil {
				status = StatusFailed
			}
			c.Sink(LinkRecord{
				TraceID: traceID, Scenario: ScenarioRealtime, GroupID: groupID,
				RingLength: 2, Edge: e.ID, EdgeFrom: e.From, EdgeTo: e.To,
				Attempt: a, RecordKind: kind, Status: status,
				TStartMS: ar.StartMS, TEndMS: ar.StartMS + ar.DurationMS,
				TimeoutMS: c.Timeout.Milliseconds(), Detail: ar.Err,
			})
		}
		if a < c.MaxAttempts && c.Backoff > 0 {
			time.Sleep(c.Backoff)
		}
	}
	return results
}

// RealtimeCheck 跑一次真实时钟慢边抽检并给出通过判定：
// 所有尝试均超时、尝试数 == maxAttempts、总耗时不短于 timeout*maxAttempts（含调度容差）。
func RealtimeCheck(groupID string, e Edge, timeout, slowLatency time.Duration, maxAttempts int) *RealtimeResult {
	client := NewSyncClient(timeout, maxAttempts, SlowTransport(slowLatency), nil)
	start := time.Now()
	ars := client.Call(context.Background(), "TRACE-RT-"+groupID, groupID, e, nil)
	elapsed := time.Since(start)
	res := &RealtimeResult{
		GroupID: groupID, Edge: e.ID,
		TimeoutMS: timeout.Milliseconds(), SlowLatencyMS: slowLatency.Milliseconds(),
		MaxAttempts: maxAttempts, Attempts: ars, ElapsedMS: elapsed.Milliseconds(),
	}
	for _, a := range ars {
		if a.Timeout {
			res.TimeoutCount++
		}
	}
	minElapsed := timeout.Milliseconds()*int64(maxAttempts) - 300 // 调度/计时器容差
	res.Passed = res.TimeoutCount == maxAttempts && len(ars) == maxAttempts &&
		res.ElapsedMS >= minElapsed && res.ElapsedMS < timeout.Milliseconds()*int64(maxAttempts)+5000
	res.Note = fmt.Sprintf(
		"真实时钟：边 %s(%s→%s) 超时预算 %dms、慢处理 %dms、尝试 %d 次；实测总耗时 %dms，超时 %d 次",
		e.ID, e.From, e.To, res.TimeoutMS, res.SlowLatencyMS, maxAttempts, res.ElapsedMS, res.TimeoutCount)
	return res
}

// AsyncEvent 是断边后改走异步平面的事件。
type AsyncEvent struct {
	TraceID string
	GroupID string
	EdgeID  string
	Key     string // 幂等键（同一业务事件重投时相同）
	Payload []byte
}

// AsyncHandler 处理异步事件；返回 error 触发总线投递重试。
type AsyncHandler func(ctx context.Context, ev AsyncEvent) error

// AsyncBus 是断边异步化的可执行实现：有界队列 + worker 池 + 至少一次投递 +
// 投递失败重试；链路记录经 Sink 输出。优雅关闭用 Close（停接新事件后排空）。
type AsyncBus struct {
	ch           chan AsyncEvent
	handler      AsyncHandler
	maxDelivery  int
	retryBackoff time.Duration
	sink         func(LinkRecord)
	wg           sync.WaitGroup
	closeOnce    sync.Once

	enqueued  atomic.Int64
	delivered atomic.Int64
	retries   atomic.Int64
	failed    atomic.Int64
}

// NewAsyncBus 建总线。queueCap 为队列容量，workers 为消费协程数。
func NewAsyncBus(workers, queueCap, maxDelivery int, backoff time.Duration, h AsyncHandler, sink func(LinkRecord)) *AsyncBus {
	if workers < 1 {
		workers = 1
	}
	if maxDelivery < 1 {
		maxDelivery = 1
	}
	return &AsyncBus{
		ch:           make(chan AsyncEvent, queueCap),
		handler:      h,
		maxDelivery:  maxDelivery,
		retryBackoff: backoff,
		sink:         sink,
	}
}

// Start 启动 workers 个消费协程。
func (b *AsyncBus) Start(ctx context.Context, workers int) {
	for i := 0; i < workers; i++ {
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case ev, ok := <-b.ch:
					if !ok {
						return
					}
					b.deliver(ctx, ev)
				}
			}
		}()
	}
}

// Publish 把事件入队（断边后的源端调用立即返回，不阻塞在下游）。
func (b *AsyncBus) Publish(ev AsyncEvent) {
	b.enqueued.Add(1)
	if b.sink != nil {
		b.sink(LinkRecord{
			TraceID: ev.TraceID, Scenario: ScenarioAsyncDemo, GroupID: ev.GroupID,
			Edge: ev.EdgeID, RecordKind: KindAsyncEnqueued, Status: StatusEnqueued,
			TStartMS: time.Now().UnixMilli(), Key: ev.Key,
			Detail: "同步边已断开：事件入异步队列，源端不等待结果",
		})
	}
	b.ch <- ev
}

// Close 关闭队列并等待全部在队事件处理完（优雅排空）。
func (b *AsyncBus) Close() {
	b.closeOnce.Do(func() { close(b.ch) })
	b.wg.Wait()
}

func (b *AsyncBus) deliver(ctx context.Context, ev AsyncEvent) {
	for attempt := 1; attempt <= b.maxDelivery; attempt++ {
		err := b.handler(ctx, ev)
		if err == nil {
			b.delivered.Add(1)
			if b.sink != nil {
				b.sink(LinkRecord{
					TraceID: ev.TraceID, Scenario: ScenarioAsyncDemo, GroupID: ev.GroupID,
					Edge: ev.EdgeID, Attempt: attempt, RecordKind: KindAsyncDelivered,
					Status: StatusDelivered, TStartMS: time.Now().UnixMilli(), Key: ev.Key,
					Detail: fmt.Sprintf("异步投递成功（第 %d 次投递）", attempt),
				})
			}
			return
		}
		if attempt < b.maxDelivery {
			b.retries.Add(1)
			if b.sink != nil {
				b.sink(LinkRecord{
					TraceID: ev.TraceID, Scenario: ScenarioAsyncDemo, GroupID: ev.GroupID,
					Edge: ev.EdgeID, Attempt: attempt, RecordKind: KindAsyncRetry,
					Status: StatusRetry, TStartMS: time.Now().UnixMilli(), Key: ev.Key,
					Detail: "投递失败：" + err.Error() + "，按策略重试",
				})
			}
			if b.retryBackoff > 0 {
				select {
				case <-time.After(b.retryBackoff):
				case <-ctx.Done():
					return
				}
			}
			continue
		}
		b.failed.Add(1)
		if b.sink != nil {
			b.sink(LinkRecord{
				TraceID: ev.TraceID, Scenario: ScenarioAsyncDemo, GroupID: ev.GroupID,
				Edge: ev.EdgeID, Attempt: attempt, RecordKind: KindAsyncFailed,
				Status: StatusFailed, TStartMS: time.Now().UnixMilli(), Key: ev.Key,
				Detail: "投递次数耗尽：" + err.Error(),
			})
		}
	}
}

// Counters 返回总线计数快照。
func (b *AsyncBus) Counters() (enqueued, delivered, retries, failed int64) {
	return b.enqueued.Load(), b.delivered.Load(), b.retries.Load(), b.failed.Load()
}

// EffectCounter 统计每个幂等键实际产生的副作用次数。
type EffectCounter struct {
	mu      sync.Mutex
	effects map[string]int
}

// NewEffectCounter 建计数器。
func NewEffectCounter() *EffectCounter { return &EffectCounter{effects: map[string]int{}} }

// Inc 记一次副作用。
func (c *EffectCounter) Inc(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.effects[key]++
	return c.effects[key]
}

// Snapshot 返回键→副作用次数拷贝。
func (c *EffectCounter) Snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int, len(c.effects))
	for k, v := range c.effects {
		out[k] = v
	}
	return out
}

// IdemEffectHandler 把骨架 idem.Store 用作异步消费端幂等表：
// 同一 Key 的事件无论重投多少次，副作用函数只执行一次；命中缓存时
// 通过 sink 写一条 async-duplicate 链路记录。
func IdemEffectHandler(store *idem.Store, effects *EffectCounter, sink func(LinkRecord)) AsyncHandler {
	return func(_ context.Context, ev AsyncEvent) error {
		_, hit := store.Do(ev.Key, func() *model.Resp {
			effects.Inc(ev.Key)
			return &model.Resp{Code: 200, Body: []byte("effect applied")}
		})
		if hit && sink != nil {
			sink(LinkRecord{
				TraceID: ev.TraceID, Scenario: ScenarioAsyncDemo, GroupID: ev.GroupID,
				Edge: ev.EdgeID, RecordKind: KindAsyncDuplicate, Status: StatusDuplicate,
				TStartMS: time.Now().UnixMilli(), Key: ev.Key,
				Detail: "幂等表命中：重复投递被抑制，副作用未重复执行",
			})
		}
		return nil
	}
}

// FlakyHandler 构造一个前 failTimes 次投递失败、之后成功的处理器（用于重试演示/测试）。
func FlakyHandler(failTimes int, calls *atomic.Int64) AsyncHandler {
	return func(_ context.Context, _ AsyncEvent) error {
		n := calls.Add(1)
		if int(n) <= failTimes {
			return fmt.Errorf("模拟下游瞬时故障 #%d", n)
		}
		return nil
	}
}

// AsyncDemoResult 是异步总线可执行性抽检的结构化结果。
type AsyncDemoResult struct {
	Dedup struct {
		Published           int            `json:"published"`
		UniqueKeys          int            `json:"unique_keys"`
		Effects             map[string]int `json:"effects"`
		TotalEffects        int            `json:"total_effects"`
		DuplicateSuppressed int            `json:"duplicate_suppressed"`
		Passed              bool           `json:"passed"`
	} `json:"dedup"`
	Retry struct {
		EventKey         string `json:"event_key"`
		DeliveryAttempts int    `json:"delivery_attempts"`
		RetryRecords     int    `json:"retry_records"`
		FinalStatus      string `json:"final_status"`
		Passed           bool   `json:"passed"`
	} `json:"retry"`
}

// RunAsyncDemo 跑两个真实总线场景：
//  1. 幂等去重：G1 断边 e1 的同一回调键发布两次，外加 G3 两条断边事件；
//  2. 投递重试：一个事件前两次投递失败、第三次成功。
//
// 返回结构化结果与全部异步链路记录（调用方落盘 async-demo-records.jsonl）。
func RunAsyncDemo() (*AsyncDemoResult, []LinkRecord) {
	var (
		mu      sync.Mutex
		records []LinkRecord
	)
	sink := func(r LinkRecord) {
		mu.Lock()
		records = append(records, r)
		mu.Unlock()
	}
	res := &AsyncDemoResult{}

	// 场景 1：幂等去重（单 worker 保证顺序，idem.Store TTL 60s）。
	store := idem.New(60 * time.Second)
	counter := NewEffectCounter()
	bus := NewAsyncBus(1, 16, 1, 0, IdemEffectHandler(store, counter, sink), sink)
	ctx := context.Background()
	bus.Start(ctx, 1)
	events := []AsyncEvent{
		{TraceID: "TRACE-ASYNC-DEMO", GroupID: "G1", EdgeID: "e1", Key: "evt-G1-e1-pay-result-001"},
		{TraceID: "TRACE-ASYNC-DEMO", GroupID: "G1", EdgeID: "e1", Key: "evt-G1-e1-pay-result-001"}, // 重复回调/重投
		{TraceID: "TRACE-ASYNC-DEMO", GroupID: "G3", EdgeID: "e1", Key: "evt-G3-e1-ledger-event-001"},
		{TraceID: "TRACE-ASYNC-DEMO", GroupID: "G3", EdgeID: "e3", Key: "evt-G3-e3-stock-confirmed-001"},
	}
	for _, ev := range events {
		bus.Publish(ev)
	}
	bus.Close()
	eff := counter.Snapshot()
	totalEffects := 0
	for _, v := range eff {
		totalEffects += v
	}
	_, delivered, _, _ := bus.Counters()
	dupSuppressed := int(delivered) - len(eff) // 每次成功投递都计数；幂等命中不产生新副作用
	// 幂等处理器对重复键也返回 nil，故 delivered == published；重复抑制数 = 发布数 - 唯一键副作用数。
	dupSuppressed = len(events) - totalEffects
	res.Dedup.Published = len(events)
	res.Dedup.UniqueKeys = len(eff)
	res.Dedup.Effects = eff
	res.Dedup.TotalEffects = totalEffects
	res.Dedup.DuplicateSuppressed = dupSuppressed
	res.Dedup.Passed = totalEffects == len(eff) && len(eff) == 3 && dupSuppressed == 1

	// 场景 2：失败重试（maxDelivery=3，前两次失败）。
	var calls atomic.Int64
	rb := NewAsyncBus(1, 4, 3, 0, FlakyHandler(2, &calls), sink)
	rb.Start(ctx, 1)
	rb.Publish(AsyncEvent{TraceID: "TRACE-ASYNC-RETRY", GroupID: "RT", EdgeID: "eX", Key: "evt-retry-demo-1"})
	rb.Close()
	_, rdelivered, rretries, rfailed := rb.Counters()
	res.Retry.EventKey = "evt-retry-demo-1"
	res.Retry.DeliveryAttempts = int(calls.Load())
	res.Retry.RetryRecords = int(rretries)
	res.Retry.FinalStatus = StatusDelivered
	if rfailed > 0 || rdelivered != 1 || calls.Load() != 3 || rretries != 2 {
		res.Retry.FinalStatus = StatusFailed
	}
	res.Retry.Passed = res.Retry.FinalStatus == StatusDelivered &&
		res.Retry.DeliveryAttempts == 3 && res.Retry.RetryRecords == 2

	return res, records
}
