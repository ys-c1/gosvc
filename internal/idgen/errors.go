package idgen

import "errors"

// ErrSeqOverflow 表示同一毫秒内序列用尽，需要等下一毫秒。
var ErrSeqOverflow = errors.New("idgen: 毫秒内序列用尽")
