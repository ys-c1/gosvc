// Package tx 提供最小事务单元：顺序执行，失败按逆序回滚。
package tx

import (
	"errors"

	"gosvc/internal/step"
)

// Unit 收集一组操作与对应补偿。
type Unit struct {
	ops  []step.Step
	undo []func() error
}

// New 建事务单元。
func New() *Unit { return &Unit{} }

// Do 追加一步操作及其补偿。undo 可为 nil。
func (u *Unit) Do(fn func() error, undo func() error) {
	u.ops = append(u.ops, step.Step{Fn: fn, Undo: undo})
}

// Len 返回步数。
func (u *Unit) Len() int { return len(u.ops) }

// Commit 顺序执行；任一步失败则逆序回滚已成功的步。
func (u *Unit) Commit() error {
	done := 0
	for i, s := range u.ops {
		if err := s.Fn(); err != nil {
			for j := i - 1; j >= 0; j-- {
				if u.ops[j].Undo != nil {
					_ = u.ops[j].Undo()
				}
			}
			_ = done
			return err
		}
		done++
	}
	return nil
}

// ErrEmpty 表示事务里没有任何步骤。
var ErrEmpty = errors.New("事务为空")

// Rollback 主动逆序回滚全部步骤（用于外部触发）。
func (u *Unit) Rollback() error {
	if len(u.ops) == 0 {
		return ErrEmpty
	}
	for j := len(u.ops) - 1; j >= 0; j-- {
		if u.ops[j].Undo != nil {
			_ = u.ops[j].Undo()
		}
	}
	return nil
}
