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

## 三层中间件预算分配实验

针对"每个接口耗时上限 800ms、串联三层中间件后总耗时叠加/翻倍"的问题，新增：

- `internal/budget/`：共享截止时间与剩余预算传播原语（`Budget.LayerTimeout = min(份额, 剩余)`）、
  分配区间/可行域计算、串行链确定性核算模型，附不变量测试（`go test ./internal/budget/`）。
- `internal/budgetbench/` + `cmd/budgetbench/`：四组分配方案
  `[800,800,800] / [300,300,300] / [250,250,250] / [150,200,400]` 在
  朴素独立超时与剩余预算传播两种纪律下的并发压测引擎，输出 JSON/CSV/Markdown 记录。

```
make budget-bench     # 完整压测，产物写入 artifacts/budget/
make budget-test      # 预算传播不变量单测
```

分析结论、证明、分配区间与四方案超限标注见 `artifacts/budget/budget-report.md`
（配套 `table.md`、`records.json`、`stress-samples.csv`、`worst-case.csv`、`run.log`）。
核心结论：朴素 `ΣT_i` 记账下三层各 800ms 的最坏总时长为 2400ms；改为共享预算逐层层递推
后总时长恒 ≤ 800ms；题设参数下可行分配区间为 `a1,a2∈[50,525]`、`a3∈[200,675]`
且 `Σa_i≤775`（δ=25ms，下限 `[50,50,200]`），域内方案实测 max ≤ 752ms。
