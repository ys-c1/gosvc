// Package retry 提供带抖动的指数退避。
//
// 第 a 次重试（a 从 0 起）的等待时长写成两项：
//
//	delay = base * 2^a + base * 2^a * jitter * u,  u 均匀取自 [-1, 1]
//
// 第一项是指数项，负责让重试随失败次数后移；第二项是抖动项，负责把同一批
// 重试时刻彼此拉开。没有抖动项时，同一时刻失败的请求会在同一个时刻一起重试，
// 下游越抖，重试越集中。
//
// 抖动取对称区间 [-1,1]，等待时长的期望仍等于指数项，抖动只增加方差、不改变
// 平均退避。单次重试跨越的时长（抖动峰到峰）是 2*jitter*base*2^a。
package retry

import (
	"math"
	"math/rand"
	"time"
)

// maxDelay 兜住式子里可能的浮点溢出（约 146 年）。
const maxDelay = time.Duration(1)<<62 - 1

// Config 是退避参数。
type Config struct {
	Base   time.Duration // 第一次重试的基准间隔，必须为正
	Jitter float64       // 抖动幅度，取 [0,1]；0 表示纯指数退避
	Max    time.Duration // 指数项上限，0 表示不封顶
}

// Backoff 按配置计算退避时长。
//
// Max 只封顶指数项，抖动在封顶之后施加。这样封顶后的重试仍然保留抖动、
// 不会在 Max 处重新同步；代价是实际等待最多可到 Max*(1+Jitter)。
type Backoff struct {
	cfg Config
	rnd *rand.Rand
}

// New 建退避器。seed 为 0 时按当前时间播种，适合生产；
// 非零 seed 让同一串参数可复现，适合测试与实验。
func New(cfg Config, seed int64) *Backoff {
	if cfg.Base <= 0 {
		cfg.Base = time.Millisecond
	}
	if cfg.Jitter < 0 || math.IsNaN(cfg.Jitter) {
		cfg.Jitter = 0
	}
	if cfg.Jitter > 1 {
		cfg.Jitter = 1
	}
	var src rand.Source
	if seed == 0 {
		src = rand.NewSource(time.Now().UnixNano())
	} else {
		src = rand.NewSource(seed)
	}
	return &Backoff{cfg: cfg, rnd: rand.New(src)}
}

// Config 返回实际生效的参数。
func (b *Backoff) Config() Config { return b.cfg }

// Delay 返回第 attempt 次重试前的等待时长（attempt 从 0 起）。
func (b *Backoff) Delay(attempt int) time.Duration {
	return b.delay(attempt, 2*b.rnd.Float64()-1)
}

// DelayU 是用给定 u∈[0,1] 算出的等待时长，u 替代随机抽样。
// 供离线推导与测试按需要取区间端点。
func (b *Backoff) DelayU(attempt int, u float64) time.Duration {
	if u < 0 {
		u = 0
	}
	if u > 1 {
		u = 1
	}
	return b.delay(attempt, 2*u-1)
}

func (b *Backoff) delay(attempt int, u float64) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	// 指数项用浮点算，避免 int64 移位在 attempt 很大时溢出。
	exp := float64(b.cfg.Base) * math.Pow(2, float64(attempt))
	if b.cfg.Max > 0 && exp > float64(b.cfg.Max) {
		exp = float64(b.cfg.Max)
	}
	d := exp * (1 + b.cfg.Jitter*u)
	if d >= float64(maxDelay) {
		return maxDelay
	}
	if d <= 0 {
		return 0
	}
	return time.Duration(d)
}

// JitterSpan 返回第 attempt 次重试抖动跨越的时长（峰到峰），即
// 2*Jitter*Base*2^attempt（受 Max 封顶后取封顶值）。它就是一次重试能摊开的宽度。
func (b *Backoff) JitterSpan(attempt int) time.Duration {
	return b.DelayU(attempt, 1) - b.DelayU(attempt, 0)
}

// JitterSpan 是包级便捷版，用给定 base 与 jitter 算第 attempt 次的抖动跨度。
func JitterSpan(base time.Duration, jitter float64, attempt int) time.Duration {
	return New(Config{Base: base, Jitter: jitter}, 1).JitterSpan(attempt)
}

// Pool 是并发安全的抖动池，持有 N 个 Backoff，按调用轮换它们。
// 这样压测时不会在全局互斥锁上排队，也就不会把压测器自己算成并发峰值。
type Pool struct {
	bs []*Backoff
	n  uint64
}

// NewPool 建抖动池；每个成员用依次错开的 seed 播种。
func NewPool(cfg Config, n int, seed int64) *Pool {
	if n < 1 {
		n = 1
	}
	p := &Pool{bs: make([]*Backoff, n)}
	for i := range p.bs {
		p.bs[i] = New(cfg, seed+int64(i)*7919)
	}
	return p
}

// Delay 从池中取一个退避器算出等待时长，并返回所用下标。
func (p *Pool) Delay(attempt int) (time.Duration, int) {
	i := int(p.n % uint64(len(p.bs)))
	p.n++
	return p.bs[i].Delay(attempt), i
}

// JitterSpan 返回第 i 个成员的抖动跨度。
func (p *Pool) JitterSpan(i, attempt int) time.Duration {
	if i < 0 || i >= len(p.bs) {
		i = 0
	}
	return p.bs[i].JitterSpan(attempt)
}
