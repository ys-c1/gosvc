package table

import "errors"

// ErrConflict 表示带版本更新时 WHERE id=? AND version=? 匹配 0 行。
var ErrConflict = errors.New("版本冲突：读取后该行已被他人更新")

// ErrNoRow 表示主键不存在。
var ErrNoRow = errors.New("行不存在")
