# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/retry/` 指数退避 + 抖动，以及下游抖动下的重试时序实验
- `cmd/gosvc/` 命令行演示
- `cmd/retrylab/` 打印抖动幅度扫描、搭配区间与四组并发峰值/时序记录

```
make test
go run ./cmd/gosvc demo
go run ./cmd/retrylab all
```

## 重试退避

第 `a` 次重试（`a` 从 0 起）的等待时长：

```
delay = base*2^a + base*2^a*jitter*(2u-1)    u∈[0,1]
```

指数项负责后移，抖动项负责把同一批重试时刻拉开。抖动对称于指数项，均值不变，
峰到峰跨度 `2*jitter*base*2^a` 就是一次重试能摊开的宽度。`Max` 只封顶指数项，
抖动在封顶之后施加：封顶后的重试仍保留抖动，不会在 `Max` 处重新同步，代价是
实际等待最多到 `Max*(1+jitter)`。

`go run ./cmd/retrylab all` 输出四节：公式取值、抖动两端代价、幅度-基数搭配区间、
四组并发峰值与时序。实验口径见 `internal/retry/experiment.go`：1000 个请求同时失败、
各重试 3 次、每次占用下游 50ms，并发峰值数重试窗口的最大重叠数，基线为
`R*service/base`（重试在 base 内均匀摊开时的并发期望）。
