package retry

import (
	"errors"
	"time"
)

// ErrExhausted 表示重试次数用尽。
var ErrExhausted = errors.New("retry: 重试次数用尽")

// SleepFunc 让 Execute 可以在测试里不真的睡。
type SleepFunc func(time.Duration)

// Execute 用退避器执行 fn，最多 attempts 次。fn 返回 nil 即成功；
// 第 a 次重试前等待 Backoff.Delay(a)。返回实际尝试次数与最后一次错误。
func Execute(cfg Config, attempts int, seed int64, fn func(attempt int) error) (int, error) {
	return ExecuteWith(cfg, attempts, seed, time.Sleep, fn)
}

// ExecuteWith 同 Execute，但等待由 sleep 完成，便于离线验证退避序列。
func ExecuteWith(cfg Config, attempts int, seed int64, sleep SleepFunc, fn func(attempt int) error) (int, error) {
	if attempts <= 0 {
		attempts = 1
	}
	b := New(cfg, seed)
	var last error
	for a := 0; a < attempts; a++ {
		if a > 0 {
			sleep(b.Delay(a - 1))
		}
		if err := fn(a); err == nil {
			return a + 1, nil
		} else {
			last = err
		}
	}
	return attempts, errors.Join(ErrExhausted, last)
}

// DelaySeries 返回前 n 次重试的等待时长，用于记录与对照。
func (b *Backoff) DelaySeries(n int) []time.Duration {
	out := make([]time.Duration, n)
	for i := range out {
		out[i] = b.Delay(i)
	}
	return out
}
