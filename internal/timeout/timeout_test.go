package timeout

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDefaultsValidate(t *testing.T) {
	if err := DefaultBudget.Validate(); err != nil {
		t.Fatalf("默认预算应合法：%v", err)
	}
	bad := Defaults{Main: 5 * time.Second, Child: 10 * time.Second, Step: time.Second}
	if bad.Validate() == nil {
		t.Fatal("子流程预算大于主流程必须拒绝")
	}
	zero := Defaults{Main: 0, Child: 0, Step: 0}
	if zero.Validate() == nil {
		t.Fatal("零预算必须拒绝")
	}
}

func TestChildInheritsParentDeadline(t *testing.T) {
	d := Defaults{Main: 50 * time.Millisecond, Child: 10 * time.Second, Step: time.Second}
	parent, cancelMain := d.MainCtx(context.Background())
	defer cancelMain()

	// 子流程想要 10s，但父预算只剩 ~50ms：必须被父 deadline 截断，
	// 否则就是只控主流程、给子流程留后门。
	child, cancel := d.ChildCtx(parent, 10*time.Second)
	defer cancel()
	dl, ok := child.Deadline()
	if !ok {
		t.Fatal("子 ctx 必须带 deadline")
	}
	if time.Until(dl) > 50*time.Millisecond {
		t.Fatalf("子流程 deadline 未被父预算截断：剩余 %v", time.Until(dl))
	}
}

func TestChildExplicitWantCapsDefault(t *testing.T) {
	d := DefaultBudget
	parent, cancelMain := context.WithTimeout(context.Background(), time.Second)
	defer cancelMain()
	child, cancel := d.ChildCtx(parent, 10*time.Millisecond)
	defer cancel()
	if dl, _ := child.Deadline(); time.Until(dl) > 10*time.Millisecond {
		t.Fatal("显式更短的子流程超时应生效")
	}
}

func TestExpiredParentGivesCancelledChild(t *testing.T) {
	d := DefaultBudget
	parent, cancelMain := context.WithCancel(context.Background())
	cancelMain()
	child, cancel := d.ChildCtx(parent, 0)
	defer cancel()
	select {
	case <-child.Done():
	default:
		t.Fatal("父预算耗尽后派生的子 ctx 必须立即取消，不得再跑")
	}
}

func TestRunChildReturnsDeadlineExceeded(t *testing.T) {
	d := DefaultBudget
	parent, cancelMain := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancelMain()
	start := time.Now()
	err := d.RunChild(parent, 0, func(ctx context.Context) error {
		<-ctx.Done() // 模拟子流程挂住，只等信号
		return ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("应返回 DeadlineExceeded，实为 %v", err)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("超时返回不应被挂住的子流程拖住")
	}
}

func TestStepCtxAlsoBoundedByParent(t *testing.T) {
	d := Defaults{Main: 20 * time.Millisecond, Child: 10 * time.Millisecond, Step: 5 * time.Millisecond}
	parent, cancelMain := d.MainCtx(context.Background())
	defer cancelMain()
	time.Sleep(15 * time.Millisecond) // 花掉大部分主预算
	step, cancel := d.StepCtx(parent, 0)
	defer cancel()
	if dl, ok := step.Deadline(); !ok || time.Until(dl) > 10*time.Millisecond {
		t.Fatalf("单步也必须受父剩余预算约束：%v", dl)
	}
}
