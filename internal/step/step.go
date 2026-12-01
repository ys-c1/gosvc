// Package step 定义事务里的一步，单独成包以免 tx 与调用方相互引用。
package step

// Step 是一步操作及其补偿。
type Step struct {
	Fn   func() error
	Undo func() error
}
