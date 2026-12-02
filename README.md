# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `cmd/gosvc/` 命令行演示

```
make test
go run ./cmd/gosvc demo
```

## 缓存—数据库双写顺序实验（`internal/cacheorder`）

针对“先删缓存 vs 先写库”的争论，提供确定性离散事件模拟、四组顺序做法
（G1 删后写+读回填 / G2 写后删+重试 / G3 写后写缓存 / G4 写后删+周期对账）、
不一致片段台账与对账记录比对，以及全局串行化吞吐基准。题目参数：并发 10/1000、缓存 TTL 60s。

```
make test                                   # 含 cacheorder 的交织证明与管线测试
go run ./cmd/cacheorder sim                 # 一键产出 artifacts/cacheorder/ 下全部 JSON/CSV/SVG/报告表
go run ./cmd/cacheorder bench               # 仅串行化 vs 并发吞吐基准
go run ./cmd/cacheorder chart               # 从 results.json 重绘 chart.svg
```

分析结论、形式化证明、窗口推导与四组占比偏差表见 `artifacts/cacheorder/REPORT.md`。
