// Package limiter 实现两种按窗口计数的限流器：固定窗口与精确滑动窗口。
//
// 两者共用同一套配额语义：标称速率 R（请求/秒）、窗口长度 W，则一个窗口内允许的
// 请求上限是 q = ceil(R*W)，该窗口的标称请求量是 R*W。
//
// 固定窗口把时间切成 [kW,(k+1)W)，每个格子独立计数：格子交界处两侧互不可见，
// 于是可以在交界前放出 q、交界后再放出 q，短时间内的放行量翻倍。
//
// 滑动窗口对最近 W 时间内的每次放行记一条时间戳；任取一个长度不超过 W 的区间，
// 其中的放行数都不超过 q。代价是每租户的内存为 O(q) = O(R*W) 条时间戳。
package limiter

import (
	"sync"
	"time"
)

// Spec 是一个窗口限流器的声明。
type Spec struct {
	RatePerSec float64       // 标称速率 R，请求/秒
	Window     time.Duration // 窗口长度 W
}

// Valid 报告参数是否可用。
func (s Spec) Valid() bool { return s.RatePerSec > 0 && s.Window > 0 }

// Quota 是单个窗口允许的请求数 q = ceil(R*W)。
// 向上取整保证窗口内的标称请求量 R*W 总能全部放行。
func (s Spec) Quota() int {
	if !s.Valid() {
		return 0
	}
	q := s.RatePerSec * s.Window.Seconds()
	n := int(q)
	if q > float64(n) {
		n++
	}
	return n
}

// AllowN 对同一时刻到达的一批 n 个请求逐个判定，返回放行数。
// 第 i 个请求用 now+i 纳秒作为虚拟到达时间，免得整批请求被压缩成同一个时间点。
func AllowN(l interface{ Allow(time.Time) bool }, now time.Time, n int) int {
	allowed := 0
	for i := 0; i < n; i++ {
		if l.Allow(now.Add(time.Duration(i))) {
			allowed++
		}
	}
	return allowed
}

// Fixed 是固定窗口限流器。窗口按 epoch 对齐：第 k 个窗口是
// [epoch+kW, epoch+(k+1)W)。
type Fixed struct {
	spec  Spec
	quota int
	epoch time.Time

	mu   sync.Mutex
	win  int64 // 当前窗口序号，-1 表示尚未开始
	used int   // 当前窗口已放行数
}

// NewFixed 建固定窗口限流器，epoch 是窗口网格的锚点。
func NewFixed(s Spec, epoch time.Time) *Fixed {
	return &Fixed{spec: s, quota: s.Quota(), epoch: epoch, win: -1}
}

// Quota 返回每窗口配额 q。
func (f *Fixed) Quota() int { return f.quota }

// Allow 以 now 为准判断并记账。
func (f *Fixed) Allow(now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.quota == 0 {
		return false
	}
	k := int64(now.Sub(f.epoch) / f.spec.Window)
	if k < 0 {
		k = 0
	}
	if k != f.win {
		// 进入新窗口：旧窗口的余额不继承，新窗口也不知道旧窗口刚放行过多少。
		f.win = k
		f.used = 0
	}
	if f.used >= f.quota {
		return false
	}
	f.used++
	return true
}

// Sliding 是精确滑动窗口限流器：保留最近 W 内每次放行的时间戳。
//
// 不变式：任意时刻 now，落在 (now-W, now] 内的放行数不超过 q。因此任取一个长度
// 不超过 W 的区间，其中的放行数也不超过 q。
type Sliding struct {
	spec  Spec
	quota int

	mu    sync.Mutex
	times []time.Time // 已放行的时间戳，按时间递增；有效区间是 times[head:]
	head  int
}

// NewSliding 建滑动窗口限流器。
func NewSliding(s Spec) *Sliding {
	return &Sliding{spec: s, quota: s.Quota()}
}

// Quota 返回每窗口配额 q。
func (s *Sliding) Quota() int { return s.quota }

// Allow 以 now 为准判断并记账。
func (s *Sliding) Allow(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.quota == 0 {
		return false
	}
	s.trim(now)
	if s.count() >= s.quota {
		return false
	}
	s.times = append(s.times, now)
	return true
}

// Count 返回最近 W 内已放行数。
func (s *Sliding) Count(now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trim(now)
	return s.count()
}

func (s *Sliding) trim(now time.Time) {
	cut := now.Add(-s.spec.Window)
	for s.head < len(s.times) && !s.times[s.head].After(cut) {
		s.head++
	}
	// 丢弃的前缀超过一半时压缩一次，摊还 O(1)。
	if s.head > 0 && s.head*2 >= len(s.times) {
		n := copy(s.times, s.times[s.head:])
		s.times = s.times[:n]
		s.head = 0
	}
}

func (s *Sliding) count() int { return len(s.times) - s.head }
