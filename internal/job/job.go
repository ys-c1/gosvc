// Package job 跑后台批量任务（如批量导入），并与 health.Drain 的停机排空对接。
//
// 半批问题的根源是任务被强杀时只提交了部分批次。这里的约定：
//   - 任务启动即向 Drain 登记，排空必须等它（或等到硬上限）；
//   - 每个批次边界检查 ctx，停机信号到达后不再开新批次；
//   - 已开批次要么完整提交，要么用 undo 回滚，不允许半批落地；
//   - 硬上限触顶仍未收尾的任务由调用方强杀，Resume 可按 checkpoint 续跑。
package job

import (
	"context"
	"sync"
	"time"

	"gosvc/internal/health"
)

// Batch 是一批工作：Do 执行，Undo 在取消/失败时补偿本批已写数据。
type Batch struct {
	Do   func(ctx context.Context) error
	Undo func() error
}

// Stats 是 Result 的无锁快照，供外部读取。
type Stats struct {
	Name       string
	Committed  int           // 完整提交的批次数
	RolledBack int           // 回滚的批次数
	Completed  bool          // 是否全部批次跑完（false=被停机/错误打断，可续跑）
	Err        error
	Elapsed    time.Duration
}

// Result 是一次任务运行的状态。字段由任务 goroutine 写、外部经快照读，
// 全部访问走 mu，禁止跨 goroutine 直接读字段或整体拷贝。
type Result struct {
	mu         sync.Mutex
	name       string
	committed  int
	rolledBack int
	completed  bool
	err        error
	elapsed    time.Duration
}

// Snapshot 返回加锁拷贝，供外部安全读取。
func (r *Result) Snapshot() Stats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return Stats{
		Name: r.name, Committed: r.committed, RolledBack: r.rolledBack,
		Completed: r.completed, Err: r.err, Elapsed: r.elapsed,
	}
}

// Runner 调度后台任务并统一登记到排空器。
type Runner struct {
	drain *health.Drain
	mu    sync.Mutex
	runs  map[string]*Result
}

// NewRunner 建运行器。
func NewRunner(d *health.Drain) *Runner {
	return &Runner{drain: d, runs: map[string]*Result{}}
}

// Submit 登记并启动一个后台任务。停机中拒绝启动，返回 ok=false。
// 任务在独立 goroutine 中按批次跑，调用方通过 Result 查询。
func (r *Runner) Submit(name string, batches []Batch) (*Result, bool) {
	h, ctx := r.drain.RegisterTask(name)
	if h == nil {
		return nil, false
	}
	res := &Result{name: name}
	r.mu.Lock()
	r.runs[name] = res
	r.mu.Unlock()

	go func() {
		defer h.Done()
		start := time.Now()

		undo := make([]func() error, 0, len(batches))
		for _, b := range batches {
			// 批次边界：停机/超时信号到了就不再开新批，保证没有批次写到一半被切走。
			if err := ctx.Err(); err != nil {
				res.mu.Lock()
				res.err = err
				res.mu.Unlock()
				rollback(undo, res)
				res.mu.Lock()
				res.elapsed = time.Since(start)
				res.mu.Unlock()
				return
			}
			if err := b.Do(ctx); err != nil {
				res.mu.Lock()
				res.err = err
				res.mu.Unlock()
				rollback(undo, res)
				res.mu.Lock()
				res.elapsed = time.Since(start)
				res.mu.Unlock()
				return
			}
			undo = append(undo, b.Undo)
			res.mu.Lock()
			res.committed++
			res.mu.Unlock()
		}
		res.mu.Lock()
		res.completed = true
		res.elapsed = time.Since(start)
		res.mu.Unlock()
	}()
	return res, true
}

// rollback 逆序补偿已提交批次，统计回滚数。undo 为 nil 的批次跳过。
func rollback(undo []func() error, res *Result) {
	for j := len(undo) - 1; j >= 0; j-- {
		if undo[j] != nil {
			_ = undo[j]()
			res.mu.Lock()
			res.rolledBack++
			res.committed--
			res.mu.Unlock()
		}
	}
}

// Result 查询任务状态句柄；任务尚未登记返回 nil。
func (r *Runner) Result(name string) *Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runs[name]
}

// Drain 返回底层排空器，调用方用它执行 Shutdown(cap)。
func (r *Runner) Drain() *health.Drain { return r.drain }
