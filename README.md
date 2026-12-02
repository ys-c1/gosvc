# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/cachekey/` 租户隔离缓存键规范（键必须显式含 `tenant_id`，含跨租户同单号不碰撞回归测试）
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `cmd/gosvc/` 命令行演示

缓存键缺租户维度导致串号的定量验证报告与仿真（四组租户数、冲突率/命中率实验、日志抽查）见
`artifacts/cache-tenant-isolation/REPORT.md`。

```
make test
go run ./cmd/gosvc demo
```
