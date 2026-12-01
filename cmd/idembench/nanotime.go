package main

import _ "unsafe"

// nanotime 返回单调时钟纳秒，比 time.Now().UnixNano() 少一次 wall+mono 拼装，
// 适合逐操作计时。go:linkname 绑定 runtime 内部函数，签名长期稳定。
//
//go:linkname nanotime runtime.nanotime
func nanotime() int64
