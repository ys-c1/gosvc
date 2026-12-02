# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/connlab/` 事务持连时间恒等式、移出集合 M=`只读 ∧ 可补偿`、池+FIFO 离散事件仿真、原子性缺口/补偿实验
- `cmd/gosvc/` 命令行演示
- `cmd/connlab/` 连接池被事务内远程调用占满的四组耗时对账实验（写 `artifacts/data/`）
- `scripts/plot_pool_curves.py` 读仿真数据画监控曲线（写 `artifacts/charts/`）

```
make test
go run ./cmd/gosvc demo

# 连接池事故分析：证明持连时间=远程耗时之和、移出 M 释放连接与原子性代价、
# 四组耗时(50/200/350/800ms) × 池 20 的占用对账与超标清单
make analysis        # = make connlab + make charts
go run ./cmd/connlab -out artifacts/data
```

完整论证、数字与监控曲线见报告：

- `docs/connection-pool-remote-report.md`（随仓库提交的完整报告，配图 `docs/charts/`、数据 `docs/data/`）
- `artifacts/connection-pool-remote-report.md`（同内容的工作区副本，图表在 `artifacts/charts/`，原始数据在 `artifacts/data/`，运行留档 `artifacts/run-output.txt`）

核心结论：事务持连时间 = 本地 SQL + 事务内远程耗时之和（本场景 1412ms = 12 + 50+800+200+350，远程占 99.15%）；
必须第一批移出事务的集合 M = 事务内「只读 ∧ 可补偿」的远程调用 = {G1 库存查询 50ms, G2 风控评估 800ms}；
池=20、峰值 λ=30 下四组 Little 占用为 1.50/24.00/6.00/10.50，唯一超标 G2（800ms `risk.evaluate`，
需求占池 120%、对 80% 水位偏差 +20pp、4 连接缺口转为 3044 峰值排队）；移出 M 后持连 1412→562ms、
峰值平台占用 16.89、最大排队 17，但须以 saga 逆序补偿闭合原子性缺口（测试与故障注入已证明）。


