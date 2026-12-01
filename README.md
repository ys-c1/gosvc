# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/filterkey/` 商品筛选查询串规范化（R1..R4，序列化前定键）
- `internal/filtercache/` 筛选结果缓存与逐条命中日志
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `cmd/gosvc/` 命令行演示

规范化分析与四组命中率核对见 `docs/cache-key-normalization.md`。

```
make test
go run ./cmd/gosvc demo
```
