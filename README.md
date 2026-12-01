# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表，三套实现：
  - `idem.go` 基线：单 map，每次读写全表 gc
  - `shard.go` 按桶分片 + 惰性周期扫描（决策变量：分片数 N、扫描周期 T）
  - `heap.go` map + 到期时间 min-heap（换数据结构，无扫描参数）
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `cmd/gosvc/` 命令行演示
- `cmd/idembench`、`cmd/feasible`、`cmd/analyze` 压测、可行域与反判对分析工具
- `artifacts/analysis/` 约束推导、空域证明与图表（入口见 `REPORT.md`）

```
make test                                   # 单测（含三套幂等表的 TTL/复用/扫描摊薄测试）
make report                                 # 压测 + 可行域 + 反判对 + 两张图
go run ./cmd/gosvc demo
```
