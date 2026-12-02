# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/dbsim/` 主备连接池与查询路由仿真（读写分离实验）
- `cmd/gosvc/` 命令行演示

```
make test
go run ./cmd/gosvc demo
go run ./cmd/gosvc dbexp   # 读写分离实验：四组报表并发 × 分离前/后
python3 scripts/build_report.py   # 由实验 CSV 生成监控曲线 report.html
```

实验产物在 `artifacts/dbexp/`：监控曲线 CSV、汇总表 summary.csv、分析 summary.md、曲线报告 report.html。
