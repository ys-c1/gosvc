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

## 队列公平调度分析（artifacts/fair-queue）

针对“大客户批量占满 FIFO 队列、小客户被挤压”的专项分析，结论与可复现实验在
[`artifacts/fair-queue/REPORT.md`](artifacts/fair-queue/REPORT.md)：

- 解析证明 FIFO 等待 `W=(p−1)·τ` 与提交量线性成正比；题定 5 vs 50 算例等待比恰为 10:1，
  D=1000 的 5:50 组复现小客户平均等待 9.54s、5s SLA 下 91/91 超时。
- 按客户轮转把小客户等待降到 0.96s（约 10 倍）且超时清零，基准切换开销下吞吐仅降 0.9%
  （零开销时吞吐不变，代价来自切换成本，附 δ 敏感性）。
- 4 个隔离维度对应 4 个方案（客户轮转 / 类别优先 / 资源 WRR / 配额 DRR），
  四组比例 × 五调度的等待与队列监控面积对账误差 <0.1%，29 行超时清单含比例、方案与时长偏差。

调度参考实现位于 [`internal/fairq/`](internal/fairq/fairq.go)（FIFO、客户 RR、类别优先、
资源 WRR、配额 DRR + 时间线与统计），`internal/fairq/fairq_test.go` 把报告关键数字固化为断言。
复现实验：

```
cd artifacts/fair-queue && python3 -I run_experiment.py && python3 -I make_charts.py
make test
```
