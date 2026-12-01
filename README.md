# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/poolq/` 池+等待队列离散事件仿真,超时起点规则集(条数=段数),Erlang C/A 模型
- `cmd/gosvc/` 命令行演示
- `cmd/poolsim/` 池大小 {8,64} × 超时 {300ms,2s} 四组压测,对照模型预测

```
make test
make poolsim
go run ./cmd/gosvc demo
```

池满后排队行为与超时起点的分析见 `artifacts/pool-timeout-report.md`。
