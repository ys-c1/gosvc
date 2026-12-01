package mw

import (
	"gosvc/internal/model"
)

// Taker 是集群共享计数的读写入口：为某租户申请一个许可。
// 实现必须并发安全，且在集群内所有实例之间共享（如远程计数服务）。
// 返回 error 表示共享存储不可达。
type Taker interface {
	Take(tenant string) (bool, error)
}

// RateLimitCluster 在本机令牌桶之外再叠一层共享计数：
// 只有本机桶放行的请求才会去申请共享许可，因此远程调用量 = 实际放行量。
// 本机桶负责单机毛刺，共享计数负责压住跨实例聚合总量。
// 共享计数失败按 fail-closed 处理（拒绝，返回 429），避免失联时放量。
func RateLimitCluster(perSec int, t Taker) model.Middleware {
	return func(next model.Handler) model.Handler {
		inner := RateLimit(perSec)(func(c *model.Ctx) {
			ok, err := t.Take(c.Req.Tenant)
			if err != nil || !ok {
				c.Abort(429)
				return
			}
			next(c)
		})
		return inner
	}
}
