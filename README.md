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

## 鉴权/限流顺序 × 审计落点实验

`cmd/auditlab` 用 `internal/mw` 的四种真实中间件（恢复、请求号、租户鉴权、令牌桶限流）
搭出四组链：`{鉴权→限流, 限流→鉴权}` × `{审计在最外层, 审计在最内层}`，
每组固定 20,000 条请求（4 租户 × 5,000，确定性虚拟时钟），并做 1,000 条无放回抽样。

```
make test            # 含 internal/audit 与 cmd/auditlab 的数字回归断言
make audit-lab       # 重跑实验，刷新 artifacts/audit_order/ 下全部产物
```

产物与结论见 `artifacts/audit_order/audit_order_report.md`：
空值率矩阵（`null_rates.csv`）、计费/审计口径对照（`billing_vs_audit.csv`）、
租户聚合与回填效果（`tenant_rollup.csv`、`backfill_*.csv`）、千条样本
（`samples.jsonl`）与焦点样本（`sample_focus.md`）。
