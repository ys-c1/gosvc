package tx

import (
	"errors"
	"testing"
)

// TestCommitSwallowsUndoError 证明 Commit 路径：
// 补偿 Undo 返回的错误被丢弃，Commit 只把前向步骤的错误返回给调用方，
// 调用方无法得知补偿已经失败——事务单元"只回滚、不回查"。
func TestCommitSwallowsUndoError(t *testing.T) {
	undoErr := errors.New("补偿下游不可用")
	undoCalls := 0
	forwardErr := errors.New("第二步失败")

	u := New()
	u.Do(func() error { return nil }, func() error {
		undoCalls++
		return undoErr // 补偿明确失败
	})
	u.Do(func() error { return forwardErr }, nil)

	got := u.Commit()

	// 1) 补偿确实只被调用了一次，没有任何重试或回查。
	if undoCalls != 1 {
		t.Fatalf("Undo 应只调用 1 次（无回查无重试），实为 %d", undoCalls)
	}
	// 2) 补偿错误被吞：返回值里只有前向错误，errors.Is 找不到 undoErr。
	if !errors.Is(got, forwardErr) {
		t.Fatalf("应返回前向步骤错误，实为 %v", got)
	}
	if errors.Is(got, undoErr) {
		t.Fatalf("补偿错误不应出现在返回值中，但实际被向上传播：%v", got)
	}
}

// TestRollbackAlwaysReturnsNil 证明 Rollback 路径：
// 即使所有补偿都失败，Rollback 除空事务外恒返回 nil——外部触发回滚的
// 调用方拿到的一定是"成功码"，这正是"补偿失败后请求仍返回成功"的根因。
func TestRollbackAlwaysReturnsNil(t *testing.T) {
	u := New()
	failed := 0
	u.Do(func() error { return nil }, func() error {
		failed++
		return errors.New("补偿失败 1")
	})
	u.Do(func() error { return nil }, func() error {
		failed++
		return errors.New("补偿失败 2")
	})

	if err := u.Rollback(); err != nil {
		t.Fatalf("补偿全部失败，Rollback 仍应返回 nil，实为 %v", err)
	}
	if failed != 2 {
		t.Fatalf("两个补偿都应被尝试，实为 %d", failed)
	}
}

// TestRollbackEmptyOnlyError 证明 Rollback 唯一会报错的情形是空事务，
// 进一步坐实：真实业务路径上它不可能把补偿失败告诉调用方。
func TestRollbackEmptyOnlyError(t *testing.T) {
	if err := New().Rollback(); !errors.Is(err, ErrEmpty) {
		t.Fatalf("空事务应返回 ErrEmpty，实为 %v", err)
	}
}
