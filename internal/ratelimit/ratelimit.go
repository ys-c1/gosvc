// Package ratelimit 提供按可配置维度分桶的令牌桶限流。
//
// 与 internal/mw 里原先的租户级实现相比，这里多了三件事：
//   - 键由维度组合显式生成，不再把租户硬编码成桶键；
//   - 桶表有全局上限，表满时新键直接拒绝，而不是无限建桶；
//   - 空闲桶按 TTL 回收，桶数随活跃键数收敛。
package ratelimit

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// 维度名。租户是锚点，终端是服务端签发的身份，指纹是客户端自报的弱标识。
const (
	DimTenant      = "tenant"
	DimTerminal    = "terminal"
	DimFingerprint = "fingerprint"
)

var (
	// ErrNoTenant 表示维度组合缺少租户锚点。
	ErrNoTenant = errors.New("限流维度必须包含 tenant")
	// ErrUnknownDim 表示出现未定义的维度名。
	ErrUnknownDim = errors.New("未知限流维度")
	// ErrWeakMix 表示同时使用了可伪造与强身份维度，属于无效组合。
	ErrWeakMix = errors.New("terminal 与 fingerprint 不能同时使用")
)

// ErrBadKey 表示维度值缺失。
var ErrBadKey = errors.New("限流键缺少维度值")

// Key 按维度组合生成桶键。调用方须先用 ValidateDims 校验组合。
func Key(dims []string, tenant, terminal, fingerprint string) (string, error) {
	if tenant == "" {
		return "", ErrNoTenant
	}
	var hasTenant, hasTerminal, hasFingerprint bool
	for _, d := range dims {
		switch d {
		case DimTenant:
			hasTenant = true
		case DimTerminal:
			hasTerminal = true
		case DimFingerprint:
			hasFingerprint = true
		default:
			return "", fmt.Errorf("%w: %q", ErrUnknownDim, d)
		}
	}
	if !hasTenant {
		return "", ErrNoTenant
	}
	if hasTerminal && hasFingerprint {
		return "", ErrWeakMix
	}
	key := "t:" + tenant
	if hasTerminal {
		if terminal == "" {
			return "", fmt.Errorf("%w: terminal 为空", ErrBadKey)
		}
		key += "\x00s:" + terminal
	}
	if hasFingerprint {
		key += "\x00f:" + fingerprint
	}
	return key, nil
}

// ValidateDims 只放行受支持的维度组合：
// {tenant}、{tenant,terminal}、{tenant,fingerprint}。
// terminal 与 fingerprint 互斥：强身份与可伪造标识混用没有意义。
func ValidateDims(dims []string) error {
	if len(dims) == 0 {
		return ErrNoTenant
	}
	seen := map[string]bool{}
	for _, d := range dims {
		if seen[d] {
			return fmt.Errorf("%w: 重复 %q", ErrUnknownDim, d)
		}
		seen[d] = true
		switch d {
		case DimTenant, DimTerminal, DimFingerprint:
		default:
			return fmt.Errorf("%w: %q", ErrUnknownDim, d)
		}
	}
	if !seen[DimTenant] {
		return ErrNoTenant
	}
	if seen[DimTerminal] && seen[DimFingerprint] {
		return ErrWeakMix
	}
	return nil
}

// Verdict 是一次限流判定结果。
type Verdict int

const (
	// Allowed 放行并消耗一个令牌。
	Allowed Verdict = iota
	// Throttled 桶内令牌不足，属于正常的按速率挤占。
	Throttled
	// Rejected 桶表已达上限，新键无法建桶，属于维度失控的连带拒绝。
	Rejected
)

func (v Verdict) String() string {
	switch v {
	case Allowed:
		return "allowed"
	case Throttled:
		return "throttled"
	case Rejected:
		return "rejected"
	default:
		return "unknown"
	}
}

// Config 是限流器参数。
type Config struct {
	PerSec float64       // 每桶每秒补充令牌数
	Burst  float64       // 桶容量，<=0 时取 PerSec
	Cap    int           // 全局桶数上限，<=0 表示不限
	Idle   time.Duration // 空闲桶回收阈值，<=0 表示不回收
}

// Limiter 是带键的令牌桶集合。
type Limiter struct {
	cfg Config

	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSweep time.Time
	rejected  int64
}

type bucket struct {
	tokens   float64
	capacity float64
	rate     float64
	last     time.Time
}

// New 建限流器。
func New(cfg Config) *Limiter {
	if cfg.Burst <= 0 {
		cfg.Burst = cfg.PerSec
	}
	now := time.Now()
	return &Limiter{cfg: cfg, buckets: map[string]*bucket{}, lastSweep: now}
}

// Allow 对键做一次判定。
func (l *Limiter) Allow(key string) Verdict {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	l.sweepLocked(now)

	b, ok := l.buckets[key]
	if !ok {
		if l.cfg.Cap > 0 && len(l.buckets) >= l.cfg.Cap {
			l.rejected++
			return Rejected
		}
		b = &bucket{tokens: l.cfg.Burst, capacity: l.cfg.Burst, rate: l.cfg.PerSec, last: now}
		l.buckets[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * b.rate
	if b.tokens > b.capacity {
		b.tokens = b.capacity
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return Allowed
	}
	return Throttled
}

// sweepLocked 按 Idle 回收空闲桶。调用方须持有 l.mu。
func (l *Limiter) sweepLocked(now time.Time) {
	if l.cfg.Idle <= 0 {
		return
	}
	if now.Sub(l.lastSweep) < l.cfg.Idle {
		return
	}
	l.lastSweep = now
	for k, b := range l.buckets {
		if now.Sub(b.last) >= l.cfg.Idle {
			delete(l.buckets, k)
		}
	}
}

// Sweep 立即回收空闲桶，返回删除数量。用于测试与运维巡检。
func (l *Limiter) Sweep(now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cfg.Idle <= 0 {
		return 0
	}
	n := 0
	for k, b := range l.buckets {
		if now.Sub(b.last) >= l.cfg.Idle {
			delete(l.buckets, k)
			n++
		}
	}
	l.lastSweep = now
	return n
}

// Len 返回当前桶数。
func (l *Limiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

// Rejected 返回因桶表满而拒绝的累计次数。
func (l *Limiter) Rejected() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rejected
}
