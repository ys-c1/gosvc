// Package timeout 定义主流程与子流程共用的超时预算。
//
// 约束：超时默认动作必须覆盖子流程。只给主流程设截止时间、子流程各跑各的，
// 等于给子流程留了不受控的后门——主流程 deadline 到了，子调用仍可无限挂住。
// 因此子流程一律从父预算派生 ctx，默认值在 Defaults 处集中声明，
// 子流程未显式给超时就继承父预算的剩余时间，而不是退化成无限等待。
package timeout

import (
	"context"
	"time"

	"gosvc/internal/model"
)

// Defaults 集中声明各层默认超时（秒级参数由 api.Options 注入覆盖）。
type Defaults struct {
	Main   time.Duration // 主流程总预算
	Child  time.Duration // 单个子流程默认预算
	Step   time.Duration // 子流程内单步默认预算
}

// DefaultBudget 是开箱默认值，部署侧可按窗口整体调。
var DefaultBudget = Defaults{
	Main:  30 * time.Second,
	Child: 10 * time.Second,
	Step:  3 * time.Second,
}

// Validate 保证预算为正且层级不倒挂：步 ≤ 子 ≤ 主。
func (d Defaults) Validate() error {
	if d.Main <= 0 || d.Child <= 0 || d.Step <= 0 {
		return model.ErrBadRequest
	}
	if d.Step > d.Child || d.Child > d.Main {
		return model.ErrBadRequest
	}
	return nil
}

// MainCtx 从主预算建顶层 ctx。
func (d Defaults) MainCtx(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, d.Main)
}

// ChildCtx 为子流程派生 ctx：取 min(显式 want, 父预算剩余时间)。
// want<=0 表示子流程不显式给超时，此时用默认 Child 与父剩余时间取小，
// 绝不允许子流程脱离父 deadline 独立存在。
func (d Defaults) ChildCtx(parent context.Context, want time.Duration) (context.Context, context.CancelFunc) {
	budget := d.Child
	if want > 0 && want < budget {
		budget = want
	}
	if dl, ok := parent.Deadline(); ok {
		if remain := time.Until(dl); remain < budget {
			budget = remain
		}
	}
	if budget <= 0 {
		// 父预算已耗尽：直接给一个已取消的 ctx，子流程立即收尾，不得再跑。
		ctx, cancel := context.WithCancel(parent)
		cancel()
		return ctx, cancel
	}
	return context.WithTimeout(parent, budget)
}

// StepCtx 为子流程内的单步派生 ctx，规则同 ChildCtx，默认取 Step。
func (d Defaults) StepCtx(parent context.Context, want time.Duration) (context.Context, context.CancelFunc) {
	budget := d.Step
	if want > 0 && want < budget {
		budget = want
	}
	if dl, ok := parent.Deadline(); ok {
		if remain := time.Until(dl); remain < budget {
			budget = remain
		}
	}
	if budget <= 0 {
		ctx, cancel := context.WithCancel(parent)
		cancel()
		return ctx, cancel
	}
	return context.WithTimeout(parent, budget)
}

// RunChild 跑一个受预算约束的子流程：ctx 到期时 fn 必须自行收尾返回，
// 若 fn 未在 deadline 内返回，RunChild 不会替它强杀（Go 无法强杀 goroutine），
// 但返回 context.DeadlineExceeded 并把泄漏计入调用方告警——这正是要求子流程
// 在批次边界检查 ctx 的原因，配合 health.Drain 的硬上限做最终兜底。
func (d Defaults) RunChild(parent context.Context, want time.Duration, fn func(ctx context.Context) error) error {
	ctx, cancel := d.ChildCtx(parent, want)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fn(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
