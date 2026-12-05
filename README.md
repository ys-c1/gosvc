# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/report/` 软删除标记统计口径核对：确定性数据集、旧/统一两套计数执行器、12 张对外报表目录、月报冻结快照
- `cmd/gosvc/` 命令行演示
- `cmd/reportcheck/` 输出口径核对 Markdown 报告

```
make test
go run ./cmd/gosvc demo
go run ./cmd/reportcheck -out artifacts/report-reconciliation.md
```
