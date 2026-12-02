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

## 并发丢写实验（internal/lostwrite）

验证“按主键盲写丢写、乐观锁拦截丢写但重试拉长尾延迟”的可运行实验：

- `internal/lostwrite/table/` 带锁行存储，模拟 `UPDATE ... WHERE id=?` 与 `UPDATE ... WHERE id=? AND version=?` 两种 SQL，每次读/写落一条操作日志
- `internal/lostwrite/cohort/` 双栅栏并发队列：N 个事务先全部读到同一旧版本再提交，使并发重合次数确定为 N-1
- `internal/lostwrite/analyze/` 只读操作日志独立重算丢写、陈旧重合与被拦截重合，输出偏差
- `internal/lostwrite/catalog/` 五张表清单，必须带版本集合 = 有并发编辑入口的表（product/inventory/price/customer，op_log 只追加除外）
- `tools/audit_ops_log.py` 独立 Python 审计器，只读 JSONL 交叉核对

```
make test                                  # 含 -race 的全部断言
go run ./cmd/lostwrite                     # 跑实验，产物在 artifacts/lostwrite/
python3 -I tools/audit_ops_log.py artifacts/lostwrite/ops_log.jsonl
```

产物：`ops_log.jsonl`（逐条操作日志）、`audit_summary.json`（分组核对与偏差）、`report.md`（完整报告）。

