# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/reconcile/` 订单列表/导出快照一致性验证：CSN MVCC 模型、RC/RR 快照证明、对账查询集合、四组并发矩阵
- `cmd/gosvc/` 命令行演示
- `cmd/reconcile/` 对账验证命令，产物写入 `artifacts/`
- `tools/pgcheck/` 可选的真实 PostgreSQL 交叉验证（独立嵌套 module）

```
make test
go run ./cmd/gosvc demo
```

## 订单列表与导出总数对账（快照隔离验证）

场景：同一人看订单列表第二页的总数与后台导出总数对不上、差三笔；列表在
事务外读、导出在事务内读，中间有别人下单，两边快照不是同一时刻。

```bash
make reconcile            # 确定性证明 + 四组矩阵（2/s、20/s × RC、RR），约 16s
go run ./cmd/reconcile proof   # 只跑毫秒级确定性证明（10 条断言）
make test                 # 含 reconcile 包的证明断言与矩阵冒烟
```

产物：

- `artifacts/reconcile-report.md` —— 中文报告：证明、同一快照查询集合定义、四组核对表与偏差明细
- `artifacts/snapshot-proof.json` —— 差 3 复刻与 RC/RR 对照的结构化结果
- `artifacts/reconcile-matrix.json` / `.csv` —— 4 组 × 逐轮观测差异、台账记录与核对偏差
- `artifacts/reconcile-query-set.json` —— 参与对账的查询集合
- `artifacts/pg/` —— 真实 PostgreSQL 18 交叉验证（`pg-cross-check.md` 等；复跑见 `tools/pgcheck/README.md`）

核心结论：RC 下每条语句取最新快照、RR 事务内钉住同一快照；两个快照的计数差
恒等于区间内提交笔数（确定性实验为 3 与 5）。需要同一快照的查询集合恰好是
参与对账的四个查询（列表第 2 页、列表总数、导出总数、导出明细），应在同一个
RR 只读事务（或同一 snapshot token）中执行。
